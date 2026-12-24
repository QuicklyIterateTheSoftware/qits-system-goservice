package targets_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// --- the allocator (qits-4171) ---

func releaseTarget(id, name string, caps map[string]bool) targets.TargetSlots {
	return targets.TargetSlots{
		ID: id, Name: name, Total: 4, Connected: true, SignedIn: true,
		Release:      targets.ReleasePoolOf(ptrInt(32000), 0),
		Capabilities: caps,
	}
}

func ptrInt(v int) *int { return &v }

func TestPlaceSkipsTargetsLackingARequiredCapability(t *testing.T) {
	fleet := []targets.TargetSlots{
		releaseTarget("a", "ws-proof", map[string]bool{"releaseIsolation": true}),
		releaseTarget("b", "workstation", map[string]bool{"kvm": true}),
		releaseTarget("c", "qits-laptop", nil),
	}
	got := targets.Allocate(fleet, []targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeRelease.String(), Requires: []string{"kvm"}}}, nil)
	if len(got) != 1 || got[0].TargetID != "b" {
		t.Fatalf("decision = %+v, want workstation, the one with kvm", got)
	}
	// It does not take an incapable target even when it is asked to avoid the capable one.
	got = targets.Allocate(fleet, []targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeRelease.String(), Requires: []string{"kvm"}, Avoiding: "b"}}, nil)
	if len(got) != 1 || got[0].TargetID != "b" {
		t.Fatalf("decision avoiding workstation = %+v, want workstation still", got)
	}
}

func TestLeaseWaitsForACapableTarget(t *testing.T) {
	disconnected := releaseTarget("d", "gone-box", map[string]bool{"kvm": true})
	disconnected.Connected = false
	fleet := []targets.TargetSlots{
		releaseTarget("a", "ws-proof", map[string]bool{"kvm": false}),
		releaseTarget("b", "workstation", nil),
		disconnected,
	}
	got := targets.Allocate(fleet, []targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeRelease.String(), Requires: []string{"kvm"}}}, nil)
	want := "waits for a target with kvm (connected: workstation=no, ws-proof=no)"
	if len(got) != 1 || got[0].Granted() || got[0].Detail != want {
		t.Fatalf("decision = %+v, want it to wait with %q", got, want)
	}

	pinned := targets.Allocate(fleet, []targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeRelease.String(), Requires: []string{"kvm"}, PinnedTo: "a"}}, nil)
	if want := "waits for a target with kvm (pinned to: ws-proof=no)"; pinned[0].Granted() || pinned[0].Detail != want {
		t.Fatalf("pinned decision = %+v, want it to wait with %q", pinned, want)
	}

	// Without a requirement nothing changes.
	plain := targets.Allocate(fleet, []targets.AllocRequest{{LeaseID: "l1", Type: apigen.SlotTypeRelease.String()}}, nil)
	if !plain[0].Granted() {
		t.Fatalf("a lease without requires waits: %+v", plain)
	}
}

func TestVolumeTargetChoosesOnlyACapableTarget(t *testing.T) {
	fleet := []targets.TargetSlots{
		releaseTarget("a", "ws-proof", nil),
		releaseTarget("b", "workstation", map[string]bool{"kvm": true}),
	}
	// ws-proof has more room, so it is chosen without a requirement.
	pending := map[string]int64{"b": 10000}
	if got := targets.VolumeTarget(fleet, pending, nil, nil, nil); got != "a" {
		t.Fatalf("volume target = %q, want ws-proof", got)
	}
	if got := targets.VolumeTarget(fleet, pending, nil, nil, []string{"kvm"}); got != "b" {
		t.Fatalf("volume target requiring kvm = %q, want workstation", got)
	}
	if got := targets.VolumeTarget(fleet[:1], nil, nil, nil, []string{"kvm"}); got != "" {
		t.Fatalf("volume target with no capable target = %q, want none", got)
	}
}

// --- the service (qits-4171) ---

func (a *admission) capabilities(targetID, caps string) {
	a.t.Helper()
	if _, err := a.pool.Exec(a.ctx, "update target set capabilities=$2::jsonb where id=$1", targetID, caps); err != nil {
		a.t.Fatalf("set capabilities of %s: %v", targetID, err)
	}
}

func (a *admission) releaseLease(workKey string, pin *string, requires ...string) (targets.LeaseView, error) {
	zero := 0
	return a.svc.CreateLease(a.ctx, admitRelease, targets.CreateLeaseInput{
		SlotType: "RELEASE", OwnerRef: workKey + "-c1", WorkKey: &workKey, ReleaseMemory: &zero, PinTargetID: pin,
		Spec:     map[string]any{"image": "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"},
		Requires: requires,
	})
}

func wantStatus(t *testing.T, err error, status int, code string) {
	t.Helper()
	se, ok := err.(*syserr.Error)
	if !ok || se.Status != status || se.Code != code {
		t.Fatalf("error = %v, want %d %s", err, status, code)
	}
}

func TestCreateLeaseRefusesAnUnknownCapability(t *testing.T) {
	a := newAdmission(t)
	_, err := a.releaseLease("rel-gpu-rr-1", nil, "gpu")
	wantStatus(t, err, http.StatusBadRequest, syserr.UnknownCapability)
	_, err = a.releaseLease("rel-twice-rr-1", nil, "kvm", "kvm")
	wantStatus(t, err, http.StatusBadRequest, syserr.UnknownCapability)
}

func TestCreateLeasePinnedToAnIncapableTargetIsRefused(t *testing.T) {
	a := newAdmission(t)
	a.capabilities(a.wsProof, `{"kvm": false, "releaseIsolation": true}`)
	_, err := a.releaseLease("rel-pinned-rr-1", &a.wsProof, "kvm")
	wantStatus(t, err, http.StatusConflict, syserr.CapabilityUnsupported)

	// A target whose runner has not reported yet is not refused: the lease waits for it.
	if _, err := a.releaseLease("rel-pinned-rr-2", &a.station, "kvm"); err != nil {
		t.Fatalf("a lease pinned to a target that reported nothing yet: %v", err)
	}
	// Without requires the pin is not refused.
	if _, err := a.releaseLease("rel-pinned-rr-3", &a.wsProof); err != nil {
		t.Fatalf("a lease without requires: %v", err)
	}
}

func TestLeaseRequiringKvmWaitsThenIsPlacedOnceACapableTargetConnects(t *testing.T) {
	a := newAdmission(t)
	a.capabilities(a.wsProof, `{"kvm": false}`)
	a.capabilities(a.station, `{"releaseIsolation": true}`)

	v, err := a.releaseLease("rel-kvm-rr-1", nil, "kvm")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var spec map[string]any
	l, err := a.svc.GetLease(a.ctx, v.ID)
	if err != nil {
		t.Fatalf("get lease: %v", err)
	}
	if err := json.Unmarshal(l.Spec, &spec); err != nil {
		t.Fatalf("spec: %v", err)
	}
	if got, _ := json.Marshal(spec["requires"]); string(got) != `["kvm"]` {
		t.Fatalf("spec.requires = %s, want [\"kvm\"]", got)
	}

	if _, err := a.svc.Pass(a.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	l, _ = a.svc.GetLease(a.ctx, v.ID)
	want := "waits for a target with kvm (connected: qits-laptop=no, workstation=no, ws-proof=no)"
	if l.State != apigen.ListLeasesStateQueued.String() || l.Detail == nil || *l.Detail != want {
		t.Fatalf("lease = %s %v, want QUEUED with %q", l.State, l.Detail, want)
	}

	a.capabilities(a.station, `{"kvm": true, "releaseIsolation": true}`)
	if _, err := a.svc.Pass(a.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	l, _ = a.svc.GetLease(a.ctx, v.ID)
	if l.State != apigen.ListLeasesStateGranted.String() || l.TargetID == nil || *l.TargetID != a.station {
		t.Fatalf("lease = %s on %v, want GRANTED on workstation %s", l.State, l.TargetID, a.station)
	}
}

func TestLeaseWhoseVolumeSitsOnAnIncapableTargetWaits(t *testing.T) {
	a := newAdmission(t)
	a.capabilities(a.wsProof, `{"kvm": false}`)
	a.capabilities(a.station, `{"kvm": true}`)
	a.volume("rel-held-rr-1", a.wsProof, time.Minute)

	v, err := a.releaseLease("rel-held-rr-1", nil, "kvm")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := a.svc.Pass(a.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	l, _ := a.svc.GetLease(a.ctx, v.ID)
	want := "waits for a target with kvm (pinned to: ws-proof=no)"
	if l.State != apigen.ListLeasesStateQueued.String() || l.Detail == nil || *l.Detail != want {
		t.Fatalf("lease = %s %v, want QUEUED with %q", l.State, l.Detail, want)
	}
}

func TestHoldPutsANewVolumeOnlyOnACapableTarget(t *testing.T) {
	a := newAdmission(t)
	a.capabilities(a.wsProof, `{"kvm": false}`)
	a.capabilities(a.station, `{"kvm": false}`)

	_, _, err := a.svc.HoldWorkVolume(a.ctx, admitRelease, "rel-vol-rr-1", nil, false, []string{"kvm"})
	wantStatus(t, err, http.StatusConflict, syserr.ReleaseTargetsBusy)
	if se := err.(*syserr.Error); se.Message != "Waits for a target with kvm (connected: qits-laptop=no, workstation=no, ws-proof=no)" {
		t.Fatalf("message = %q", se.Message)
	}
	_, _, err = a.svc.HoldWorkVolume(a.ctx, admitRelease, "rel-vol-rr-1", &a.wsProof, false, []string{"kvm"})
	wantStatus(t, err, http.StatusConflict, syserr.CapabilityUnsupported)
	_, _, err = a.svc.HoldWorkVolume(a.ctx, admitRelease, "rel-vol-rr-1", nil, false, []string{"gpu"})
	wantStatus(t, err, http.StatusBadRequest, syserr.UnknownCapability)

	// qits-laptop has the least release memory, so it is chosen only because it alone has kvm.
	a.capabilities(a.laptop, `{"kvm": true}`)
	v, _, err := a.svc.HoldWorkVolume(a.ctx, admitRelease, "rel-vol-rr-1", nil, false, []string{"kvm"})
	if err != nil || allocDeref(v.TargetName) != "qits-laptop" {
		t.Fatalf("hold = %+v, %v; want it on qits-laptop", v, err)
	}
}

func TestTargetViewShowsItsCapabilities(t *testing.T) {
	a := newAdmission(t)
	a.capabilities(a.station, `{"kvm": true, "releaseIsolation": true, "hostname": "workstation"}`)
	v, err := a.svc.GetTargetView(a.ctx, a.station)
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if c := object(v.Capabilities); c["kvm"] != true || c["releaseIsolation"] != true {
		t.Fatalf("capabilities = %s, want kvm and releaseIsolation", v.Capabilities)
	}
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["capabilities"]; !ok {
		t.Fatalf("the target view's JSON has no capabilities: %s", raw)
	}
	none, err := a.svc.GetTargetView(a.ctx, a.laptop)
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	raw, _ = json.Marshal(none)
	m = nil
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["capabilities"]; ok {
		t.Fatalf("a target that reported nothing shows capabilities: %s", raw)
	}
}
