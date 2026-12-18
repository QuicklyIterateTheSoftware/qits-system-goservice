package targets_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// TargetLeaseChanged is published only when the lease's published view changes (qits-4152). A
// memory resize changes nothing the event carries; each one used to publish, which woke
// qits-release, whose next resize published again: about 1000 identical events a minute.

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

func TestResizingARunningLeasePublishesNoRepeatedView(t *testing.T) {
	f := newOfflineFleet(t)
	id := runningReleaseAt6000(f, "resize-quiet")
	// The first write after a start publishes the view once: nothing is known of it yet.
	same := 6000
	if _, err := f.svc.ResizeLease(f.ctx, id, admitRelease, &same); err != nil {
		t.Fatalf("resize: %v", err)
	}
	if got := len(f.outbox.leaseEvents(id)); got != 1 {
		t.Fatalf("events after the first resize = %d, want 1", got)
	}

	// Shrink, grow back through a pass, and resize to what it holds, again and again.
	for i := 0; i < 20; i++ {
		f.shrinkAndGrowBack(id)
		if _, err := f.svc.ResizeLease(f.ctx, id, admitRelease, &same); err != nil {
			t.Fatalf("resize %d: %v", i, err)
		}
	}
	if got := len(f.outbox.leaseEvents(id)); got != 1 {
		t.Fatalf("events after resizes that change no published field = %d, want 1", got)
	}

	// A real change publishes once.
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: id, State: "EXITED"}}})
	evs := f.outbox.leaseEvents(id)
	if len(evs) != 2 || evs[1].payload["state"] != "EXITED" {
		t.Fatalf("events after the lease exited = %d (%v), want 2, the last EXITED", len(evs), evs)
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
	l.ReleaseMemory = &mb // memory is not part of the view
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
	d := "waits"
	l.Detail = &d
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
