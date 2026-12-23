package targets_test

import (
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/ids"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// A runner that pulls before it drains (pullsBeforeDrain, qits-4786) keeps serving after a pin
// move until it says UpgradeReady for the version it was told; a pin back at its version calls the
// rollover off with an Upgrade to its own version.

func capableHello(version string) protocol.Hello {
	h := helloAt(version)
	h.Capabilities["pullsBeforeDrain"] = true
	h.PullsBeforeDrain = true
	return h
}

func ready(v string) protocol.UpgradeReady { return protocol.UpgradeReady{Version: &v} }

// stillServes: the target reads CONNECTED and a queued workspace lease is placed on it.
func (r *leaseRig) stillServes(t *testing.T, targetID string) {
	t.Helper()
	if v, _ := r.svc.GetTargetView(r.ctx, targetID); v.ConnectionState.String() != "CONNECTED" || v.UpgradingTo != nil {
		t.Fatalf("it reads %s %v, want CONNECTED", v.ConnectionState, v.UpgradingTo)
	}
	r.exec(`update target set login_claude='PRESENT', login_checked_at=now() where id=$1`, targetID)
	ws := r.lease("WORKSPACE", leaseRelease, "ws-"+ids.New().String(), nil, nil, "QUEUED")
	if _, err := r.svc.Pass(r.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	if l := r.leaseRow(ws); l.State == "QUEUED" || l.TargetID == nil || *l.TargetID != targetID {
		t.Fatalf("a queued lease is %s on %v (%v), want it placed on the serving target", l.State, l.TargetID, *l.Detail)
	}
}

func TestRolloverACapableRunnerServesUntilItHasPulled(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connectWith(lab, capableHello(leasePin))
	s.clear()

	if _, err := r.svc.SetRunnerImage(r.ctx, lab, goImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != goPin || up["image"] != goImage {
		t.Fatalf("upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack != nil {
		t.Fatalf("a capable runner got an Ack at the pin move: %v", ack)
	}
	r.stillServes(t, lab)

	// An UpgradeReady for another version is ignored, and the pending Upgrade is sent again.
	s.clear()
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready("2026.1111.1"))
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != goPin {
		t.Fatalf("after a stale upgradeReady, upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack != nil {
		t.Fatalf("a stale upgradeReady drained it: %v", ack)
	}
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState.String() != "CONNECTED" {
		t.Fatalf("after a stale upgradeReady it reads %s", v.ConnectionState)
	}

	// UpgradeReady for the pending version drains it.
	s.clear()
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("the draining Ack = %v", ack)
	}
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState.String() != "UPGRADING" || v.UpgradingTo == nil || *v.UpgradingTo != goPin {
		t.Fatalf("after upgradeReady it reads %s %v", v.ConnectionState, v.UpgradingTo)
	}
	// A third version while it drains: it stays draining, toward the new one.
	s.clear()
	third := "registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1225.3"
	v, err := r.svc.SetRunnerImage(r.ctx, lab, third, pinOp)
	if err != nil {
		t.Fatalf("set third: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != "2026.1225.3" {
		t.Fatalf("third upgrade = %v", up)
	}
	if v.ConnectionState.String() != "UPGRADING" || *v.UpgradingTo != "2026.1225.3" {
		t.Fatalf("after a third version it reads %s %v", v.ConnectionState, v.UpgradingTo)
	}
}

func TestRolloverAnUpgradeReadyWithNothingPendingIsIgnored(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connectWith(lab, capableHello(leasePin))
	s.clear()
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, protocol.UpgradeReady{})
	if len(s.typed(protocol.TypeAck))+len(s.typed(protocol.TypeUpgrade)) != 0 {
		t.Fatalf("frames = %v", s.frames)
	}
	r.stillServes(t, lab)
}

func TestRolloverAThirdVersionRetargetsAPendingRollover(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connectWith(lab, capableHello(leasePin))
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, goImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	third := "registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1225.3"
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, third, pinOp); err != nil {
		t.Fatalf("set third: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != "2026.1225.3" {
		t.Fatalf("upgrade = %v", up)
	}
	// The old pending version no longer drains it; the new one does.
	s.clear()
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	if ack := s.last(protocol.TypeAck); ack != nil {
		t.Fatalf("the superseded version drained it: %v", ack)
	}
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready("2026.1225.3"))
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("the draining Ack = %v", ack)
	}
}

// A capable runner told to upgrade, then the pin cleared back to its version: Upgrade to its own
// version calls the rollover off and it keeps serving.
func TestRolloverAClearedPinCallsACapableRunnersRolloverOff(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connectWith(lab, capableHello(leasePin))
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, goImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	s.clear()
	if _, err := r.svc.ClearRunnerImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != leasePin || up["image"] != svcImage {
		t.Fatalf("call-off upgrade = %v", up)
	}
	r.stillServes(t, lab)
	// Its UpgradeReady for the called-off version, arriving late, is ignored.
	s.clear()
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	if ack := s.last(protocol.TypeAck); ack != nil {
		t.Fatalf("a called-off rollover drained it: %v", ack)
	}
	// A second clear sends nothing: no rollover is pending.
	if _, err := r.svc.ClearRunnerImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("second clear: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up != nil {
		t.Fatalf("a second clear sent %v", up)
	}
}

// A capable runner that already drains after its UpgradeReady, then the pin cleared: called off and
// serving again.
func TestRolloverAClearedPinTakesADrainingCapableRunnerBack(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connectWith(lab, capableHello(leasePin))
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, goImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	s.clear()
	if _, err := r.svc.ClearRunnerImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != leasePin {
		t.Fatalf("call-off upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("the serving Ack = %v", ack)
	}
	r.stillServes(t, lab)
}

// A capable runner that greets on another version than its pin keeps serving and is told to upgrade.
func TestRolloverACapableHelloOnAnotherVersionServes(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, goImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	s := r.connectWith(lab, capableHello(leasePin))
	if up := s.last(protocol.TypeUpgrade); up == nil || up["version"] != goPin {
		t.Fatalf("upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("its Ack = %v, want 4 slots", ack)
	}
	r.stillServes(t, lab)
	r.svc.OnUpgradeReady(r.ctx, lab, s.id, ready(goPin))
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState.String() != "UPGRADING" {
		t.Fatalf("after upgradeReady it reads %s", v.ConnectionState)
	}
	// A reconnect derives the rollover anew from its Hello: the drained session is gone with it.
	r.drop(lab)
	next := r.connectWith(lab, capableHello(goPin))
	if next.last(protocol.TypeUpgrade) != nil {
		t.Fatal("a runner at its pin was told to upgrade")
	}
	r.stillServes(t, lab)
}
