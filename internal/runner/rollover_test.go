package runner

import (
	"context"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// qits-4786: a runner that pulls before it drains carries its pending rollover on its session while
// it serves; draining turns it into upgradingTo, serving again or a new Hello clears it, and it
// dies with the session.
func TestRegistryPendingRollover(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	ctx := context.Background()
	s := newPortSender("c1")
	r.Register("t1", "client", s)
	r.MarkGreeted(ctx, "c1", "2026.1", map[string]any{"pullsBeforeDrain": true}, "")

	if p, d, pulls, ok := r.Rollover("c1"); !ok || p != "" || d || !pulls {
		t.Fatalf("fresh = %q %v %v %v", p, d, pulls, ok)
	}
	r.SetPendingUpgrade("c1", "2026.2")
	if p, d, _, _ := r.Rollover("c1"); p != "2026.2" || d {
		t.Fatalf("pending = %q draining %v", p, d)
	}
	if st, _, _ := r.ConnectionStateOf("t1"); st != apigen.TargetConnectionStateConnected {
		t.Fatalf("a pending rollover reads %s, want CONNECTED", st)
	}
	r.MarkDraining("c1", "2026.2")
	if p, d, _, _ := r.Rollover("c1"); p != "2026.2" || !d {
		t.Fatalf("draining = %q %v", p, d)
	}
	if st, up, _ := r.ConnectionStateOf("t1"); st != apigen.TargetConnectionStateUpgrading || *up != "2026.2" {
		t.Fatalf("draining reads %s", st)
	}
	if !r.MarkServing("c1") {
		t.Fatal("MarkServing refused")
	}
	if p, d, _, _ := r.Rollover("c1"); p != "" || d {
		t.Fatalf("served again = %q %v", p, d)
	}

	r.SetPendingUpgrade("c1", "2026.3")
	r.MarkGreeted(ctx, "c1", "2026.1", nil, "")
	if p, _, pulls, _ := r.Rollover("c1"); p != "" || pulls {
		t.Fatalf("a new Hello kept %q (pulls %v)", p, pulls)
	}

	r.SetPendingUpgrade("c1", "2026.3")
	r.Unregister(ctx, "c1")
	if _, _, _, ok := r.Rollover("c1"); ok {
		t.Fatal("the rollover outlived its session")
	}
	r.SetPendingUpgrade("c1", "x") // an unknown session: a no-op
	if r.Session("c1") != nil {
		t.Fatal("an unknown session answered")
	}
}
