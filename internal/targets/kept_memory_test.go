package targets_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// A runner keeps a lease's larger memory limit after a shrink while the smaller one would kill
// something in its container (qits-4348). The pool counts that memory until the runner reports the
// smaller limit. f.lab offers 16000 MB.

const idleBytes = 128 * targets.MBBytes

func (f *offlineFleet) resize(leaseID string, mb int) {
	f.t.Helper()
	if _, err := f.svc.ResizeLease(f.ctx, leaseID, admitRelease, &mb); err != nil {
		f.t.Fatalf("resize to %d: %v", mb, err)
	}
}

func (f *offlineFleet) pass() {
	f.t.Helper()
	if _, err := f.svc.Pass(f.ctx); err != nil {
		f.t.Fatalf("pass: %v", err)
	}
}

func (f *offlineFleet) granted(leaseID string) int32 {
	f.t.Helper()
	l := f.leaseRow(leaseID)
	if l.ReleaseMemory == nil {
		f.t.Fatalf("lease %s has no release memory", leaseID)
	}
	return *l.ReleaseMemory
}

// poolUsed is what the target view shows and what the capacity answer holds, which must agree.
func (f *offlineFleet) poolUsed() int {
	f.t.Helper()
	v, err := f.svc.GetTargetView(f.ctx, f.lab)
	if err != nil || v.ReleaseMemory == nil {
		f.t.Fatalf("target view: %+v %v", v.ReleaseMemory, err)
	}
	c, err := f.svc.Capacity(f.ctx, apigen.SlotTypeRelease.String())
	if err != nil {
		f.t.Fatalf("capacity: %v", err)
	}
	for _, e := range c.Targets {
		if e.Name == "lab" && e.Held != v.ReleaseMemory.Used {
			f.t.Fatalf("capacity holds %d MB, the target view %d", e.Held, v.ReleaseMemory.Used)
		}
	}
	return int(v.ReleaseMemory.Used)
}

// keptAt is a RUNNING lease whose container keeps limitMB after its grant shrank to idle.
func (f *offlineFleet) keptAt(ownerRef string, limitMB int64) string {
	f.t.Helper()
	id := f.lease("RELEASE", admitRelease, ownerRef, ptrStr("rr-"+ownerRef), &f.lab, nil, "RUNNING")
	if _, err := f.pool.Exec(f.ctx, "update lease set release_memory=$2 where id=$1", id, limitMB); err != nil {
		f.t.Fatalf("size lease: %v", err)
	}
	g := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, limitMB*targets.MBBytes, &g)
	f.resize(id, 0)
	f.reportLimit(id, limitMB*targets.MBBytes, &g)
	return id
}

func (f *offlineFleet) idleRunning(ownerRef string) string {
	f.t.Helper()
	id := f.lease("RELEASE", admitRelease, ownerRef, ptrStr("rr-"+ownerRef), &f.lab, nil, "RUNNING")
	f.resize(id, 0)
	return id
}

func TestAKeptLimitIsNotHandedOutTwiceAndIsFreedOnceTheShrinkIsReported(t *testing.T) {
	f := newOfflineFleet(t)
	kept := f.keptAt("kept", 10000)
	other := f.idleRunning("other")
	if got := f.poolUsed(); got != 10128 {
		t.Fatalf("used with a kept limit = %d, want 10128", got)
	}
	f.resize(other, 8000)
	f.pass()
	if got := f.granted(other); got != 0 {
		t.Fatalf("the kept memory was handed out again: other holds %d MB", got)
	}

	g := f.leaseRow(kept).MemoryGeneration
	f.reportLimit(kept, idleBytes, &g)
	// The report itself asks for the pass.
	deadline := time.Now().Add(10 * time.Second)
	for f.granted(other) != 8000 {
		if time.Now().After(deadline) {
			t.Fatal("the reported shrink freed no memory for the growth that waited")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := f.poolUsed(); got != 8128 {
		t.Fatalf("used after the shrink = %d, want 8128", got)
	}
}

func TestARunnerWithoutGenerationsHoldsItsReportedLimitToo(t *testing.T) {
	f := newOfflineFleet(t)
	id := f.keptAt("old-runner", 10000)
	f.reportLimit(id, 10000*targets.MBBytes, nil)
	if got := f.poolUsed(); got != 10000 {
		t.Fatalf("used = %d, want 10000", got)
	}
	f.reportLimit(id, idleBytes, nil)
	if got := f.poolUsed(); got != 128 {
		t.Fatalf("used after the shrink = %d, want 128", got)
	}
}

func TestALeaseGrowsIntoItsOwnKeptMemory(t *testing.T) {
	f := newOfflineFleet(t)
	id := f.keptAt("regrow", 15000)
	f.resize(id, 2000)
	f.pass()
	if got := f.granted(id); got != 2000 {
		t.Fatalf("a step that needs less than the kept limit is granted %d MB, want 2000", got)
	}
	if got := f.poolUsed(); got != 15000 {
		t.Fatalf("used = %d, want the kept 15000 once", got)
	}
	f.resize(id, 15800)
	f.pass()
	if got := f.granted(id); got != 15800 {
		t.Fatalf("a growth past the kept limit is granted %d MB, want 15800", got)
	}
	// The report is from before the growth: the grant counts.
	if got := f.poolUsed(); got != 15800 {
		t.Fatalf("used = %d, want 15800", got)
	}
}

// Usually the shrink is seconds away, so the memory goes to who asked first. One kept past the
// grace is not coming back: the lease that holds it takes it, or both would wait for good.
func TestKeptMemoryGoesToTheOlderAskUntilItIsKeptTooLong(t *testing.T) {
	f := newOfflineFleet(t)
	kept := f.keptAt("younger", 10000)
	other := f.idleRunning("older")
	f.resize(other, 8000)
	f.resize(kept, 9000)
	f.pass()
	if o, k := f.granted(other), f.granted(kept); o != 0 || k != 0 {
		t.Fatalf("granted older %d and younger %d MB, want neither yet", o, k)
	}
	if _, err := f.pool.Exec(f.ctx, "update lease set release_memory_requested_at = release_memory_requested_at - interval '2 minutes' where id = any($1::uuid[])", []string{kept, other}); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if o, k := f.granted(other), f.granted(kept); o != 0 || k != 9000 {
		t.Fatalf("granted older %d and younger %d MB, want 0 and 9000", o, k)
	}
	if got := f.poolUsed(); got != 10128 {
		t.Fatalf("used = %d, want 10128", got)
	}
}

func TestALeaseThatEndedOrHasNoContainerKeepsNothing(t *testing.T) {
	f := newOfflineFleet(t)
	ended := f.keptAt("ended", 10000)
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: ended, State: "EXITED"}}})
	if got := f.poolUsed(); got != 0 {
		t.Fatalf("an exited lease holds %d MB", got)
	}

	recreated := f.keptAt("recreated", 10000)
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{}) // no word of it: what it last reported counts
	if got := f.poolUsed(); got != 10000 {
		t.Fatalf("an unreported lease holds %d MB, want 10000", got)
	}
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: recreated, State: "STARTING"}}})
	if got := f.poolUsed(); got != 128 {
		t.Fatalf("a lease with no container holds %d MB, want its idle 128", got)
	}
}

func TestARequeuedLeaseTakesNoLimitToItsNextTarget(t *testing.T) {
	f := newOfflineFleet(t)
	id := f.lease("RELEASE", admitRelease, "requeued", nil, &f.lab, nil, "GRANTED")
	bytes := int64(10000 * targets.MBBytes)
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "STARTING", MemoryLimitBytes: &bytes}}})
	if got := f.poolUsed(); got != 10000 {
		t.Fatalf("a created container's limit counts %d MB, want 10000", got)
	}
	since := f.drop(f.lab)
	f.svc.EndingDeadlineTick(f.ctx, since.Add(24*time.Hour))
	if l := f.leaseRow(id); l.MemoryLimitBytes != nil || l.TargetID != nil && *l.TargetID == f.lab {
		t.Fatalf("after the requeue: state %s target %v limit %v", l.State, l.TargetID, l.MemoryLimitBytes)
	}
}
