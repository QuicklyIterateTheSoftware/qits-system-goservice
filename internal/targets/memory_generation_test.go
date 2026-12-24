package targets_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// A reported memory limit counts only for the memory generation it was applied for (qits-3983).
// A command's end shrinks a RELEASE lease to idle and the next command's resize grows it straight
// back; until the runner has applied both, it still reports the pre-shrink limit, which equals the
// new grant and must not read as applied.

const sixGB = int64(6000) * targets.MBBytes

// runningReleaseAt6000 is a RUNNING RELEASE lease on f.lab holding 6000 MB of release memory.
func runningReleaseAt6000(f *offlineFleet, ownerRef string) string {
	f.t.Helper()
	id := f.lease("RELEASE", admitRelease, ownerRef, ptrStr("rr-"+ownerRef), &f.lab, nil, "RUNNING")
	if _, err := f.pool.Exec(f.ctx, "update lease set release_memory=6000 where id=$1", id); err != nil {
		f.t.Fatalf("size lease: %v", err)
	}
	return id
}

func (f *offlineFleet) reportLimit(leaseID string, bytes int64, generation *int64) {
	f.t.Helper()
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{
		LeaseID: leaseID, State: "RUNNING", MemoryLimitBytes: &bytes, MemoryLimitGeneration: generation,
	}}})
}

func (f *offlineFleet) viewedLimit(leaseID string) *int64 {
	f.t.Helper()
	v, err := f.svc.GetLeaseView(f.ctx, leaseID)
	if err != nil {
		f.t.Fatalf("get lease view: %v", err)
	}
	return v.MemoryLimitBytes
}

// shrinkAndGrowBack ends a command (resize to 0) and starts the next (resize to 6000, granted by
// a pass), answering the lease's memory generation before the shrink.
func (f *offlineFleet) shrinkAndGrowBack(leaseID string) int64 {
	f.t.Helper()
	before := f.leaseRow(leaseID).MemoryGeneration
	zero, six := 0, 6000
	if _, err := f.svc.ResizeLease(f.ctx, leaseID, admitRelease, &zero); err != nil {
		f.t.Fatalf("resize to 0: %v", err)
	}
	if got := f.leaseRow(leaseID).MemoryGeneration; got != before+1 {
		f.t.Fatalf("memory generation after the shrink = %d, want %d", got, before+1)
	}
	if _, err := f.svc.ResizeLease(f.ctx, leaseID, admitRelease, &six); err != nil {
		f.t.Fatalf("resize to 6000: %v", err)
	}
	if _, err := f.svc.Pass(f.ctx); err != nil {
		f.t.Fatalf("pass: %v", err)
	}
	l := f.leaseRow(leaseID)
	if l.ReleaseMemory == nil || *l.ReleaseMemory != 6000 || l.ReleaseMemoryRequested != nil {
		f.t.Fatalf("the growth back to 6000 MB was not granted: releaseMemory=%v requested=%v", l.ReleaseMemory, l.ReleaseMemoryRequested)
	}
	if l.MemoryGeneration != before+2 {
		f.t.Fatalf("memory generation after the growth = %d, want %d", l.MemoryGeneration, before+2)
	}
	return before
}

func TestAStaleMemoryLimitReportIsNotApplied(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "stale-limit")
	g := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, sixGB, &g)
	if got := f.viewedLimit(id); got == nil || *got != sixGB {
		t.Fatalf("memoryLimitBytes before the resize = %v, want %d", got, sixGB)
	}

	f.shrinkAndGrowBack(id)

	// The runner has not applied the shrink yet: its report still names the pre-shrink generation.
	f.reportLimit(id, sixGB, &g)
	if got := f.viewedLimit(id); got != nil {
		t.Fatalf("memoryLimitBytes from the stale pre-shrink report = %d, want null", *got)
	}

	current := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, sixGB, &current)
	if got := f.viewedLimit(id); got == nil || *got != sixGB {
		t.Fatalf("memoryLimitBytes at the current generation = %v, want %d", got, sixGB)
	}
}

func TestAMemoryLimitReportWithoutAGenerationIsAnsweredAsBefore(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "legacy-limit")
	f.shrinkAndGrowBack(id)

	f.reportLimit(id, sixGB, nil)
	if got := f.viewedLimit(id); got == nil || *got != sixGB {
		t.Fatalf("memoryLimitBytes from a runner without generations = %v, want %d", got, sixGB)
	}
	if l := f.leaseRow(id); l.MemoryLimitGeneration != nil {
		t.Fatalf("memory limit generation stored = %d, want null", *l.MemoryLimitGeneration)
	}
}

func TestTheEstateSendsTheMemoryGeneration(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "estate-generation")
	f.shrinkAndGrowBack(id)

	frame, err := f.svc.EstateOf(f.ctx, f.lab)
	if err != nil {
		t.Fatalf("estate: %v", err)
	}
	want := f.leaseRow(id).MemoryGeneration
	for _, e := range frame["leases"].([]map[string]any) {
		if e["leaseId"] != id {
			continue
		}
		if e["memory"] != "6000m" {
			t.Fatalf("estate memory = %v, want 6000m", e["memory"])
		}
		if got, ok := e["memoryGeneration"].(int64); !ok || got != want {
			t.Fatalf("estate memoryGeneration = %v, want %d", e["memoryGeneration"], want)
		}
		return
	}
	t.Fatalf("lease %s is not in the estate", id)
}

// UpdateLease writes a lease back whole. A row that was read before the shrink and is written back
// after the growth must not take the memory generation back with it, or the stale report it carries
// would read as applied again. Its callers hold the row lock (qits-5159); this is the second guard.
func TestAWriteBackFromBeforeTheResizeKeepsTheMemoryGeneration(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "write-back")
	g := f.leaseRow(id).MemoryGeneration
	readBefore := f.leaseRow(id)

	f.shrinkAndGrowBack(id)
	current := f.leaseRow(id).MemoryGeneration

	bytes := sixGB
	readBefore.MemoryLimitBytes, readBefore.MemoryLimitGeneration = &bytes, &g
	if _, err := f.q.UpdateLease(f.ctx, targets.LeaseToUpdateParams(readBefore)); err != nil {
		t.Fatalf("write back: %v", err)
	}
	if got := f.leaseRow(id).MemoryGeneration; got != current {
		t.Fatalf("memory generation after the stale write-back = %d, want %d", got, current)
	}
	if got := f.viewedLimit(id); got != nil {
		t.Fatalf("memoryLimitBytes after the stale write-back = %d, want null", *got)
	}
}

// Applying a new memory limit in OnInventory publishes TargetLeaseChanged once so
// waiting callers (qits-release) wake immediately instead of polling, while stale
// or repeated inventory reports publish nothing.
func TestApplyingMemoryLimitPublishesLeaseChangedOnce(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "limit-event")
	g := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, sixGB, &g)
	before := len(f.outbox.leaseEvents(id))
	if before != 1 {
		t.Fatalf("events after initial limit report = %d, want 1", before)
	}

	// Repeated identical inventory heartbeat publishes nothing.
	f.reportLimit(id, sixGB, &g)
	if got := len(f.outbox.leaseEvents(id)); got != before {
		t.Fatalf("events after repeated limit report = %d, want %d", got, before)
	}

	// Shrink and grow back: stale generation report publishes nothing.
	f.shrinkAndGrowBack(id)
	afterResize := len(f.outbox.leaseEvents(id))
	f.reportLimit(id, sixGB, &g)
	if got := len(f.outbox.leaseEvents(id)); got != afterResize {
		t.Fatalf("events after stale generation report = %d, want %d", got, afterResize)
	}

	// Runner confirms the current generation's limit: publishes once immediately.
	current := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, sixGB, &current)
	evs := f.outbox.leaseEvents(id)
	if len(evs) != afterResize+1 {
		t.Fatalf("events after applying new limit = %d, want %d", len(evs), afterResize+1)
	}
	if got, ok := evs[len(evs)-1].payload["memoryLimitBytes"].(float64); !ok || int64(got) != sixGB {
		t.Fatalf("memoryLimitBytes in event = %v, want %d", evs[len(evs)-1].payload["memoryLimitBytes"], sixGB)
	}

	// Another heartbeat at the same generation publishes nothing.
	f.reportLimit(id, sixGB, &current)
	if got := len(f.outbox.leaseEvents(id)); got != afterResize+1 {
		t.Fatalf("events after second current-generation heartbeat = %d, want %d", got, afterResize+1)
	}
}
