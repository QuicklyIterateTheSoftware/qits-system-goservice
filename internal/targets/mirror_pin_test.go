package targets_test

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The per-target node mirror pin (qits-5049): a target's own image is its Ack's nodeMirror.image
// instead of the service pin's, and nothing else of the Ack moves.

const (
	svcMirror = "registry.qits.wohlben.eu/qits/qits-mirror-node-go:1.2.3"
	goMirror  = "registry.qits.wohlben.eu/qits/qits-mirror-node-go:2026.1224.7"
)

// mirrorRig has the target lab, which keeps every mirror, on the service pin svcMirror.
func mirrorRig(t *testing.T) (*leaseRig, string) {
	r := leaseNewRig(t, func(cfg *config.Config) {
		cfg.Targets.MirrorNodeImage, cfg.Targets.MirrorNodeImageVersion = "qits/qits-mirror-node-go", "1.2.3"
	}, nil)
	lab := r.target("lab", 8000)
	r.exec("update target set image_mirror=true, node_mirror_client_id='mirror-lab', node_mirror_client_secret='s' where id=$1", lab)
	return r, lab
}

func mirrorPinOf(v targets.TargetView) runner.Pin {
	return runner.Pin{Version: v.NodeMirrorPin.Version, Image: v.NodeMirrorPin.Image, Source: v.NodeMirrorPin.Source.String()}
}

func TestMirrorPinAChangeReachesAConnectedRunnerAtOnce(t *testing.T) {
	r, lab := mirrorRig(t)
	s := r.connect(lab)
	first := leaseJSON(t, s.last(protocol.TypeAck))
	if mirror := leaseJSON(t, s.last(protocol.TypeAck)["nodeMirror"]); mirror != nodeMirrorBeforeGoPrefix {
		t.Fatalf("without an image of its own the nodeMirror is\n%s\nwant it as before\n%s", mirror, nodeMirrorBeforeGoPrefix)
	}
	other := r.connect(r.target("other", 8000))
	other.clear()
	s.clear()

	onlyTheImage := func(what, image string) {
		t.Helper()
		ack := s.last(protocol.TypeAck)
		if ack == nil {
			t.Fatalf("%s sent no Ack", what)
		}
		if got, want := leaseJSON(t, ack), strings.Replace(first, svcMirror, image, 1); got != want {
			t.Fatalf("%s: the Ack is\n%s\nwant\n%s", what, got, want)
		}
		if s.last(protocol.TypeUpgrade) != nil {
			t.Fatalf("%s told the runner to upgrade", what)
		}
		s.clear()
	}
	// Twice: the second Ack is the first to the byte, so the runner, which compares, replaces nothing.
	for range 2 {
		v, err := r.svc.SetMirrorImage(r.ctx, lab, " "+goMirror+" ", pinOp)
		if err != nil {
			t.Fatalf("set: %v", err)
		}
		if v.NodeMirrorImage == nil || *v.NodeMirrorImage != goMirror ||
			mirrorPinOf(v) != (runner.Pin{Version: "2026.1224.7", Image: goMirror, Source: apigen.TargetRunnerPinSourceTarget.String()}) ||
			v.ConnectionState != apigen.TargetConnectionStateConnected || v.RunnerImage != nil {
			t.Fatalf("view after the set = %v %+v %v", v.NodeMirrorImage, v.NodeMirrorPin, v.ConnectionState)
		}
		onlyTheImage("the set", goMirror)
	}
	// It stays across a reconnect.
	s = r.connect(lab)
	if nm := s.last(protocol.TypeAck)["nodeMirror"].(map[string]any); nm["image"] != goMirror {
		t.Fatalf("after a reconnect the image is %v", nm["image"])
	}
	s.clear()

	v, err := r.svc.ClearMirrorImage(r.ctx, lab, pinOp)
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if v.NodeMirrorImage != nil || mirrorPinOf(v) != (runner.Pin{Version: "1.2.3", Image: svcMirror, Source: apigen.TargetRunnerPinSourceService.String()}) {
		t.Fatalf("view after the clear = %v %+v", v.NodeMirrorImage, v.NodeMirrorPin)
	}
	onlyTheImage("the clear", svcMirror)
	if _, err := r.svc.ClearMirrorImage(r.ctx, lab, pinOp); err != nil {
		t.Fatalf("second clear: %v", err)
	}
	onlyTheImage("the second clear", svcMirror)

	if other.last(protocol.TypeAck) != nil {
		t.Fatal("another target's runner was sent an Ack")
	}
	if r.auditOutcomes(targets.AuditMirrorImageSet, "SET") != 2 || r.auditOutcomes(targets.AuditMirrorImageClear, "CLEARED") != 1 ||
		r.auditOutcomes(targets.AuditMirrorImageClear, "NOOP") != 1 {
		t.Fatalf("audit = %+v", r.audit(&lab))
	}
}

// Set while no runner is connected, the image comes with the Ack of the next Hello. A stored image
// that is no longer accepted, the Java mirror's for one, is the service pin's in the Ack, the list of
// targets and the pins.
func TestMirrorPinReachesADisconnectedTargetAtItsNextHello(t *testing.T) {
	r, lab := mirrorRig(t)
	if _, err := r.svc.SetMirrorImage(r.ctx, lab, goMirror, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	image := func() any {
		return r.connect(lab).last(protocol.TypeAck)["nodeMirror"].(map[string]any)["image"]
	}
	if got := image(); got != goMirror {
		t.Fatalf("image = %v", got)
	}
	for _, stale := range []string{"registry.qits.wohlben.eu/qits/other:1", "registry.qits.wohlben.eu/qits/qits-mirror-node:2026.1223.1"} {
		r.exec("update target set node_mirror_image=$2 where id=$1", lab, stale)
		if got := image(); got != svcMirror {
			t.Fatalf("image of the stale pin %s = %v", stale, got)
		}
		// The view keeps the stored image and says what counts.
		views, err := r.svc.ListTargets(r.ctx)
		if err != nil || len(views) != 1 || views[0].NodeMirrorImage == nil || *views[0].NodeMirrorImage != stale ||
			mirrorPinOf(views[0]) != (runner.Pin{Version: "1.2.3", Image: svcMirror, Source: apigen.TargetRunnerPinSourceService.String()}) {
			t.Fatalf("list with the stale pin %s = %+v, %v", stale, views, err)
		}
		pins, err := r.svc.RunnerImagePins(r.ctx)
		if err != nil {
			t.Fatalf("pins: %v", err)
		}
		for _, p := range pins.Pins {
			if strings.HasPrefix(p.Image, "qits/qits-mirror-node") && (p.Image != "qits/qits-mirror-node-go" || p.Version != "1.2.3") {
				t.Errorf("pins with the stale pin %s hold %s:%s", stale, p.Image, p.Version)
			}
		}
		r.exec("update target set registration_token_subject='reg-lab' where id=$1", lab)
		if script, err := r.svc.InstallScriptFor(r.ctx, "reg-lab"); err != nil || !strings.Contains(script, svcImage) {
			t.Fatalf("install with the stale pin %s: %v", stale, err)
		}
	}
}

// A target whose mirrors are off takes the image, and still runs no mirror.
func TestMirrorPinStartsNoMirror(t *testing.T) {
	r, lab := mirrorRig(t)
	r.exec("update target set git_mirror=false, artifacts_mirror=false, image_mirror=false where id=$1", lab)
	s := r.connect(lab)
	if _, err := r.svc.SetMirrorImage(r.ctx, lab, goMirror, pinOp); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := leaseJSON(t, s.last(protocol.TypeAck)["nodeMirror"]); got != `{"git":false}` {
		t.Fatalf("nodeMirror = %s", got)
	}
}

func TestMirrorPinRefusals(t *testing.T) {
	r, lab := mirrorRig(t)
	for _, bad := range []string{"", ownImage, "registry.qits.wohlben.eu/qits/qits-mirror-node:2026.1223.1", "docker.io/library/alpine:3", "registry.qits.wohlben.eu/qits/qits-mirror-node-go"} {
		_, err := r.svc.SetMirrorImage(r.ctx, lab, bad, pinOp)
		leaseWant(t, err, 400, "")
	}
	if row := r.targetRow(lab); row.NodeMirrorImage != nil {
		t.Fatalf("a refused image was stored: %s", *row.NodeMirrorImage)
	}
	_, err := r.svc.SetMirrorImage(r.ctx, "00000000-0000-4000-8000-000000000999", goMirror, pinOp)
	leaseWant(t, err, 404, "")
	_, err = r.svc.ClearMirrorImage(r.ctx, "not-an-id", pinOp)
	leaseWant(t, err, 404, "")
}
