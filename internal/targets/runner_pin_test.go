package targets_test

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The per-target runner pin (qits-4294): a target's own runner image holds its runner to that tag
// instead of the service pin, and clearing it rolls the target back to the service pin.

const (
	ownPin   = "2026.1223.7"
	ownImage = "registry.qits.wohlben.eu/qits/qits-system-runner:" + ownPin
	svcImage = "registry.qits.wohlben.eu/qits/qits-system-runner:" + leasePin
)

var pinOp = targets.Operator{Actor: "alice", Roles: "qits:admin"}

func helloAt(version string) protocol.Hello {
	return protocol.Hello{
		RunnerVersion: version, CapabilityVersion: protocol.CapabilityVersion, Slots: 4,
		Capabilities: map[string]any{"docker": true, "releaseIsolation": true, "hostname": "node-1"},
	}
}

func TestRunnerPinIsTheTargetsOwnImageElseTheServicePin(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if got := r.svc.RunnerPin(r.targetRow(lab)); got != (runner.Pin{Version: leasePin, Image: svcImage, Source: runner.PinSourceService}) {
		t.Fatalf("pin without an image of its own = %+v", got)
	}
	v, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	want := runner.Pin{Version: ownPin, Image: ownImage, Source: runner.PinSourceTarget}
	if got := r.svc.RunnerPin(r.targetRow(lab)); got != want {
		t.Fatalf("pin with its own image = %+v", got)
	}
	if v.RunnerImage == nil || *v.RunnerImage != ownImage || v.RunnerPin != want {
		t.Fatalf("view = %v %+v", v.RunnerImage, v.RunnerPin)
	}
	// Another target keeps the service pin.
	other := r.target("other", 0)
	if got := r.svc.RunnerPin(r.targetRow(other)); got.Source != runner.PinSourceService || got.Version != leasePin {
		t.Fatalf("another target's pin = %+v", got)
	}
}

// A runner at its target's own image is not drained, even though it differs from the service pin.
func TestRunnerPinAHelloAtTheTargetsOwnImageServes(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	s := r.connectWith(lab, helloAt(ownPin))
	if up := s.last(protocol.TypeUpgrade); up != nil {
		t.Fatalf("a runner at its target's own image was told to upgrade: %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("its Ack = %v, want 4 slots", ack)
	}
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState != "CONNECTED" {
		t.Fatalf("it reads %s", v.ConnectionState)
	}
}

// A runner at the service pin on a target with its own image is drained and told to upgrade to it.
func TestRunnerPinAHelloAtTheServicePinUpgradesToTheTargetsOwnImage(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	s := r.connectWith(lab, helloAt(leasePin))
	up := s.last(protocol.TypeUpgrade)
	if up == nil || up["version"] != ownPin || up["image"] != ownImage {
		t.Fatalf("upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("its Ack = %v, want 0 slots", ack)
	}
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState != "UPGRADING" || v.UpgradingTo == nil || *v.UpgradingTo != ownPin {
		t.Fatalf("it reads %s %v", v.ConnectionState, v.UpgradingTo)
	}
}

// Setting the image on a connected runner tells it to upgrade at once; clearing it again, before it
// rolled over, takes it back into serving at the service pin.
func TestRunnerPinAChangeReachesAConnectedRunnerAtOnce(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("first Ack = %v", ack)
	}
	s.clear()

	v, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	up := s.last(protocol.TypeUpgrade)
	if up == nil || up["version"] != ownPin || up["image"] != ownImage {
		t.Fatalf("upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("the draining Ack = %v", ack)
	}
	if v.ConnectionState != "UPGRADING" || v.UpgradingTo == nil || *v.UpgradingTo != ownPin {
		t.Fatalf("after the set it reads %s %v", v.ConnectionState, v.UpgradingTo)
	}
	s.clear()

	v, err = r.svc.ClearRunnerImage(r.ctx, lab, pinOp)
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if up := s.last(protocol.TypeUpgrade); up != nil {
		t.Fatalf("a runner at the service pin was told to upgrade: %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("the serving Ack = %v", ack)
	}
	if v.RunnerImage != nil || v.RunnerPin.Source != runner.PinSourceService || v.ConnectionState != "CONNECTED" {
		t.Fatalf("after the clear it reads %v %+v %s", v.RunnerImage, v.RunnerPin, v.ConnectionState)
	}
	if r.auditOutcomes(targets.AuditRunnerImageSet, "SET") != 1 || r.auditOutcomes(targets.AuditRunnerImageClear, "CLEARED") != 1 {
		t.Fatalf("audit = %+v", r.audit(&lab))
	}
}

// Clearing the image of a target whose runner runs it rolls the runner back to the service pin.
func TestRunnerPinClearingRollsTheTargetBackToTheServicePin(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	s := r.connectWith(lab, helloAt(ownPin))
	s.clear()
	if _, err := r.svc.ClearRunnerImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("clear: %v", err)
	}
	up := s.last(protocol.TypeUpgrade)
	if up == nil || up["version"] != leasePin || up["image"] != svcImage {
		t.Fatalf("upgrade = %v", up)
	}
	if ack := s.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("the draining Ack = %v", ack)
	}
	// Its successor at the service pin serves.
	next := r.connect(lab)
	if ack := next.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("the successor's Ack = %v", ack)
	}
	if next.last(protocol.TypeUpgrade) != nil {
		t.Fatal("the successor at the service pin was told to upgrade")
	}
	// A second clear is a no-op, still audited.
	if _, err := r.svc.ClearRunnerImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("second clear: %v", err)
	}
	if r.auditOutcomes(targets.AuditRunnerImageClear, "NOOP") != 1 {
		t.Fatalf("audit = %+v", r.audit(&lab))
	}
}

func TestRunnerPinRefusesAnotherRepositoryAndAnUnknownTarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	for _, bad := range []string{
		"",
		"registry.qits.wohlben.eu/qits/workspace:2026.1",
		"docker.io/library/alpine:3",
		"registry.qits.wohlben.eu/qits/qits-system-runner",
		"registry.qits.wohlben.eu/qits/qits-system-runner@sha256:" + strings.Repeat("a", 64),
	} {
		_, err := r.svc.SetRunnerImage(r.ctx, lab, bad, pinOp)
		leaseWant(t, err, 400, "")
	}
	if row := r.targetRow(lab); row.RunnerImage != nil {
		t.Fatalf("a refused image was stored: %s", *row.RunnerImage)
	}
	_, err := r.svc.SetRunnerImage(r.ctx, "00000000-0000-4000-8000-000000000999", ownImage, pinOp)
	leaseWant(t, err, 404, "")
	_, err = r.svc.ClearRunnerImage(r.ctx, "not-an-id", pinOp)
	leaseWant(t, err, 404, "")
}

// install.sh fetched with a target's pending registration token installs its effective pin.
func TestRunnerPinTheInstallScriptOfATargetInstallsItsOwnImage(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.exec("update target set registration_token_subject='reg-lab' where id=$1", lab)
	if _, err := r.svc.SetRunnerImage(r.ctx, lab, ownImage, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	script, err := r.svc.InstallScriptFor(r.ctx, "reg-lab")
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	if !strings.Contains(script, ownImage) {
		t.Fatal("the target's install script does not install its own image")
	}
	script, err = r.svc.InstallScriptFor(r.ctx, "an-operator")
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	if !strings.Contains(script, svcImage) || strings.Contains(script, ownImage) {
		t.Fatal("an operator's install script does not install the service pin")
	}
}
