package targets_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// TargetLeaseChanged is published when a lease's state changes or a process in it is OOM-killed
// (qits-4152, qits-5566). Its memory and its detail are read from the lease. The one other event
// tells qits-release that a limit it waits for is applied.

func (o *recordingOutbox) leaseEvents(leaseID string) []recordedEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []recordedEvent
	for _, e := range o.events {
		if e.name == "TargetLeaseChanged" && e.payload["leaseId"] == leaseID {
			out = append(out, e)
		}
	}
	return out
}

func (f *offlineFleet) wantLeaseEvents(id, when string, want int) {
	f.t.Helper()
	if evs := f.outbox.leaseEvents(id); len(evs) != want {
		f.t.Fatalf("events %s = %d (%v), want %d", when, len(evs), evs, want)
	}
}

func TestAMemoryChangeNobodyWaitsForPublishesNothing(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "resize-quiet")
	seen := len(f.outbox.leaseEvents(id))

	// It gives its memory back, and the runner lowers the limit.
	zero := 0
	if _, err := f.svc.ResizeLease(f.ctx, id, admitRelease, &zero); err != nil {
		t.Fatalf("resize to 0: %v", err)
	}
	g := f.leaseRow(id).MemoryGeneration
	f.reportLimit(id, 128<<20, &g)
	f.wantLeaseEvents(id, "after it gave memory back", seen)

	// It asks for more: the ask alone is no event.
	six := 6000
	if _, err := f.svc.ResizeLease(f.ctx, id, admitRelease, &six); err != nil {
		t.Fatalf("resize to 6000: %v", err)
	}
	f.wantLeaseEvents(id, "after it asked for more", seen)

	// Its end is another state: one event each.
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "EXITED"}}})
	f.wantLeaseEvents(id, "after it exited", seen+1)
	if evs := f.outbox.leaseEvents(id); evs[seen].payload["state"] != "EXITED" {
		t.Fatalf("the last event = %v, want EXITED", evs[seen].payload)
	}
}

// Each OOM kill in a running lease is told: qits-workspaces tells the workspace's agent of it.
func TestEachOomKillOfARunningLeaseIsPublishedOnce(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "oom-kills")
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "RUNNING"}}})
	before := len(f.outbox.leaseEvents(id))
	for i, kills := range []int64{1, 1, 2, 2, 3} {
		f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{
			LeaseID: id, State: "RUNNING", OomKills: &kills, OomEvents: &kills}}})
		f.wantLeaseEvents(id, fmt.Sprintf("after report %d", i+1), before+int(kills))
		evs := f.outbox.leaseEvents(id)
		if last := evs[len(evs)-1].payload; last["oomKills"] != float64(kills) || last["state"] != "RUNNING" {
			t.Fatalf("the event = %v, want RUNNING with %d kills", last, kills)
		}
	}
}

type failingOutbox struct {
	fail  bool
	names []string
}

func (o *failingOutbox) Publish(_ context.Context, name string, _ any) error {
	if o.fail {
		return errors.New("outbox down")
	}
	o.names = append(o.names, name)
	return nil
}

func TestLeaseChangedPublishesEachViewOnce(t *testing.T) {
	ctx := context.Background()
	out := &failingOutbox{}
	ev := targets.NewEvents(out, nil, slog.Default())
	tid := "target-1"
	l := store.Lease{ID: "lease-1", OwnerApp: admitRelease, OwnerRef: "rr-1", SlotType: "RELEASE", TargetID: &tid, State: "RUNNING"}

	ev.LeaseChanged(ctx, l, nil)
	mb := int32(512)
	limit := int64(512) << 20
	why := "waits to grow"
	l.ReleaseMemory, l.MemoryLimitBytes, l.Detail = &mb, &limit, &why // no part of the view
	ev.LeaseChanged(ctx, l, nil)
	if len(out.names) != 1 {
		t.Fatalf("published %d events for one view, want 1", len(out.names))
	}

	kills := int64(1)
	l.OomKills = &kills
	ev.LeaseChanged(ctx, l, nil)
	if len(out.names) != 2 {
		t.Fatalf("published %d events after an OOM kill, want 2", len(out.names))
	}

	// A publish that fails is tried again on the next call with the same view.
	l.State = "ENDING"
	out.fail = true
	ev.LeaseChanged(ctx, l, nil)
	out.fail = false
	ev.LeaseChanged(ctx, l, nil)
	if len(out.names) != 3 {
		t.Fatalf("published %d events after a failed publish and its retry, want 3", len(out.names))
	}

	// An ended lease is forgotten; another lease has its own view.
	l.State = "ENDED"
	ev.LeaseChanged(ctx, l, nil)
	other := l
	other.ID = "lease-2"
	ev.LeaseChanged(ctx, other, nil)
	if len(out.names) != 5 {
		t.Fatalf("published %d events, want 5", len(out.names))
	}
}
