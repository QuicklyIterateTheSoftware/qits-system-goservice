package targets_test

import (
	"encoding/json"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// qits-4739: a WORKSPACE or DESK lease that names its project goes only to a runner that keeps
// projects' session files apart.

const (
	projOwner = "qits-workspaces"
	projID    = "3f2a9c14-7d5e-4b86-9a01-c2d3e4f50617"
	projCaps  = `{"projectSessions":true}`
	projNone  = `{"releaseIsolation":true,"projectSessions":false}`
)

func projSpec(project any) map[string]any {
	return map[string]any{"image": leaseImage, targets.SpecProject: project}
}

func projIn(slot, ref string, spec map[string]any) targets.CreateLeaseInput {
	return targets.CreateLeaseInput{SlotType: slot, OwnerRef: ref, WorkKey: leasePtr("w-" + ref), Spec: spec}
}

// projTarget is a signed-in target whose connected runner reported caps.
func (r *leaseRig) projTarget(name, caps string) (string, *leaseSender) {
	r.t.Helper()
	id := r.target(name, 0)
	r.exec("update target set login_claude='PRESENT', login_kimi='PRESENT' where id=$1", id)
	return id, r.projConnect(id, caps)
}

func (r *leaseRig) projConnect(id, caps string) *leaseSender {
	r.t.Helper()
	return r.connectWith(id, protocol.Hello{RunnerVersion: leasePin, CapabilityVersion: protocol.CapabilityVersion, Slots: 4, Capabilities: jsonMap(r.t, caps)})
}

func (r *leaseRig) projCreate(in targets.CreateLeaseInput) string {
	r.t.Helper()
	v, err := r.svc.CreateLease(r.ctx, projOwner, in)
	if err != nil {
		r.t.Fatalf("create %s: %v", in.OwnerRef, err)
	}
	return v.ID
}

// projOld is a queued lease stored without a project, as one from before PROJECT_REQUIRED is: no
// door makes one now.
func (r *leaseRig) projOld(slot, ref string) string {
	r.t.Helper()
	return r.lease(slot, projOwner, ref, leasePtr("w-"+ref), nil, "QUEUED")
}

func (r *leaseRig) projPass() {
	r.t.Helper()
	if _, err := r.svc.Pass(r.ctx); err != nil {
		r.t.Fatalf("pass: %v", err)
	}
}

func (r *leaseRig) wantQueued(id, detail string) {
	r.t.Helper()
	if l := r.leaseRow(id); l.State != "QUEUED" || l.Detail == nil || *l.Detail != detail {
		r.t.Fatalf("lease = %s %q, want QUEUED with %q", l.State, allocDeref(l.Detail), detail)
	}
}

func (r *leaseRig) wantGranted(id, target string) {
	r.t.Helper()
	if l := r.leaseRow(id); l.State != "GRANTED" || l.TargetID == nil || *l.TargetID != target {
		r.t.Fatalf("lease = %s on %s (%s), want GRANTED on %s", l.State, allocDeref(l.TargetID), allocDeref(l.Detail), target)
	}
}

// projInEstate is the spec of lease id in the last estate s was sent; false when it is not there.
func projInEstate(s *leaseSender, id string) (map[string]any, bool) {
	frame := s.last(protocol.TypeEstate)
	if frame == nil {
		return nil, false
	}
	for _, l := range frame["leases"].([]map[string]any) {
		if l["leaseId"] == id {
			spec, _ := l["spec"].(map[string]any)
			return spec, true
		}
	}
	return nil, false
}

func TestProjectALeaseWaitsForARunnerThatKeepsSessionsApart(t *testing.T) {
	for name, reserved := range map[string]bool{"plain": false, "reserved": true} {
		t.Run(name, func(t *testing.T) {
			const slot = "WORKSPACE"
			r := leaseNewRig(t, nil, nil)
			r.projTarget("old", projNone)
			silent, _ := r.projTarget("silent", `{"docker":true}`)
			in := projIn(slot, "1", projSpec(projID))
			in.Reserved = reserved
			id := r.projCreate(in)
			plain := r.projOld(slot, "2")
			r.projPass()
			r.wantQueued(id, "waits for a target with projectSessions (connected: old=no, silent=no)")
			if l := r.leaseRow(plain); l.State != "GRANTED" {
				t.Fatalf("a lease without a project = %s %s", l.State, allocDeref(l.Detail))
			}
			// The same wait says the same, so it publishes nothing.
			before := len(r.outbox.named("TargetLeaseChanged"))
			r.projPass()
			if got := len(r.outbox.named("TargetLeaseChanged")); got != before {
				t.Fatalf("an unchanged wait published %d lease change(s)", got-before)
			}
			// Its runner is upgraded: one target is enough, and the other holds nothing up.
			s := r.projConnect(silent, projCaps)
			r.projPass()
			r.wantGranted(id, silent)
			leaseEventually(t, "an estate with the project", func() bool {
				spec, ok := projInEstate(s, id)
				return ok && spec[targets.SpecProject] == projID
			})
			view, err := r.svc.GetTargetView(r.ctx, silent)
			if err != nil || object(view.Capabilities)["projectSessions"] != true {
				t.Fatalf("view = %s, %v", view.Capabilities, err)
			}
		})
	}
}

func TestProjectALeaseGoesPastATargetThatCannot(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	r.projTarget("a-old", projNone)
	able, _ := r.projTarget("b-new", projCaps)
	for _, ref := range []string{"1", "2", "3"} {
		id := r.projCreate(projIn("WORKSPACE", ref, projSpec(projID)))
		r.projPass()
		r.wantGranted(id, able)
	}
}

func TestProjectADoorThatKnowsTheTargetRefuses(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	old, _ := r.projTarget("old", projNone)
	able, _ := r.projTarget("new", projCaps)

	pinned := projIn("WORKSPACE", "pinned", projSpec(projID))
	pinned.PinTargetID = &old
	_, err := r.svc.CreateLease(r.ctx, projOwner, pinned)
	leaseWant(t, err, 409, syserr.ProjectSessionsUnsupported)
	pinned.PinTargetID = &able
	r.projCreate(pinned)

	// Its work volume is on the old target. The pin does not move it.
	held := projIn("WORKSPACE", "held", projSpec(projID))
	r.projVolume(*held.WorkKey, old)
	held.PinTargetID = &able
	_, err = r.svc.CreateLease(r.ctx, projOwner, held)
	leaseWant(t, err, 409, syserr.ProjectSessionsUnsupported)

	// Pinned to a target that does not exist: it waits.
	nowhere := projIn("WORKSPACE", "nowhere", projSpec(projID))
	nowhere.PinTargetID = leasePtr("00000000-0000-4000-8000-000000000999")
	r.projCreate(nowhere)
}

func (r *leaseRig) projVolume(key, target string) {
	r.t.Helper()
	r.exec("insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ($1,$2,$3,$4,now())",
		projOwner, key, target, targets.WorkVolumeName(key, target))
}

// The volume or the pin fixes the lease to a target without it: it waits, whatever others can.
func TestProjectALeaseFixedToATargetThatCannotWaits(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	old, _ := r.projTarget("old", projCaps)
	r.projTarget("new", projCaps)
	onVolume, pinned := projIn("WORKSPACE", "volume", projSpec(projID)), projIn("WORKSPACE", "pin", projSpec(projID))
	r.projVolume(*onVolume.WorkKey, old)
	pinned.PinTargetID = &old
	r.exec("update target set quarantined_at=now() where id=$1", old) // nothing is placed yet
	a, b := r.projCreate(onVolume), r.projCreate(pinned)
	// Its runner is put back to an older one while they wait.
	r.projConnect(old, projNone)
	r.exec("update target set quarantined_at=null where id=$1", old)
	r.projPass()
	for _, id := range []string{a, b} {
		r.wantQueued(id, "waits for a target with projectSessions (pinned to: old=no)")
	}
	r.projConnect(old, projCaps)
	r.projPass()
	r.wantGranted(a, old)
	r.wantGranted(b, old)
}

func TestProjectANewSpecAndARefreshKeepTheRule(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab, _ := r.projTarget("lab", projNone)
	id := r.projOld("DESK", "1")
	r.projPass()
	r.wantGranted(id, lab)
	r.exec("update lease set state='RUNNING', started_at=now() where id=$1", id)
	was := r.leaseRow(id)

	_, err := r.svc.ReplaceLeaseSpec(r.ctx, id, projOwner, projSpec(projID))
	leaseWant(t, err, 409, syserr.ProjectSessionsUnsupported)
	if now := r.leaseRow(id); *now.SpecHash != *was.SpecHash || targets.ProjectOf(now.Spec) != "" {
		t.Fatalf("a refused spec was kept: %s", now.Spec)
	}

	// On a runner that can, the project is a new spec like any other.
	s := r.projConnect(lab, projCaps)
	s.clear()
	v, err := r.svc.ReplaceLeaseSpec(r.ctx, id, projOwner, projSpec(projID))
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if *v.SpecHash == *was.SpecHash || v.State != "RUNNING" || object(v.Spec)[targets.SpecProject] != projID {
		t.Fatalf("rolled = %+v", v)
	}
	if spec, ok := projInEstate(s, id); !ok || spec[targets.SpecProject] != projID {
		t.Fatalf("the estate's spec = %v, %t", spec, ok)
	}
	if _, err := r.svc.RefreshLeaseByOwner(r.ctx, id, projOwner); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	// The runner is put back to an older one: a refresh would make the container with the shared files.
	s = r.projConnect(lab, projNone)
	_, err = r.svc.RefreshLeaseByOwner(r.ctx, id, projOwner)
	leaseWant(t, err, 409, syserr.ProjectSessionsUnsupported)
	if _, ok := projInEstate(s, id); !ok {
		t.Fatal("a running lease was left out of the estate: the runner would remove its container")
	}
	// Taking the project off is no way around that.
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, id, projOwner, leaseSpec())
	leaseWant(t, err, 400, syserr.ProjectRequired)
}

func TestProjectANewSpecWithoutOneIsRefused(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		kept := r.projCreate(projIn("WORKSPACE", "kept-"+slot, projSpec(projID)))
		old := r.projOld(slot, "old-"+slot)
		for what, spec := range map[string]map[string]any{"absent": leaseSpec(), "null": projSpec(nil)} {
			_, err := r.svc.CreateLease(r.ctx, projOwner, projIn("WORKSPACE", "new", spec))
			leaseWant(t, err, 400, syserr.ProjectRequired)
			if !strings.Contains(err.Error(), "spec.project") {
				t.Errorf("%s: %v does not name spec.project", what, err)
			}
			for _, id := range []string{kept, old} {
				was := r.leaseRow(id)
				_, err = r.svc.ReplaceLeaseSpec(r.ctx, id, projOwner, spec)
				leaseWant(t, err, 400, syserr.ProjectRequired)
				if now := r.leaseRow(id); *now.SpecHash != *was.SpecHash {
					t.Errorf("%s: a refused spec was kept: %s", what, now.Spec)
				}
			}
		}
	}
	if ls, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{}); err != nil || len(ls) != 4 {
		t.Fatalf("%d leases, %v; want the 4 made here", len(ls), err)
	}
	// The other types are not asked for one.
	release := leaseReleaseIn("rel-rr-1-a", "rel-rr-1", 0)
	r.projCreate(release)
	build := leaseReleaseIn("rel-rr-1-b", "rel-rr-1", 100)
	build.SlotType, build.ImageBuild = "IMAGE_BUILD", map[string]any{"dockerfile": "Dockerfile"}
	r.projCreate(build)
	r.projCreate(adhocInput("1"))
}

// A lease from before the rule keeps its agent: it is in its runner's estate, listed, refreshed and
// ended, on any runner.
func TestProjectALeaseFromBeforeTheRuleKeepsWorking(t *testing.T) {
	for name, caps := range map[string]string{"an older runner": projNone, "a runner that keeps sessions apart": projCaps} {
		t.Run(name, func(t *testing.T) {
			r := leaseNewRig(t, nil, nil)
			lab, _ := r.projTarget("lab", caps)
			id := r.projOld("WORKSPACE", "1")
			r.projPass()
			r.wantGranted(id, lab)
			r.exec("update lease set state='RUNNING', started_at=now() where id=$1", id)
			s := r.projConnect(lab, caps)
			if spec, ok := projInEstate(s, id); !ok || spec[targets.SpecProject] != nil {
				t.Fatalf("the estate's spec = %v, %t", spec, ok)
			}
			s.clear()
			v, err := r.svc.RefreshLeaseByOwner(r.ctx, id, projOwner)
			if err != nil || v.Generation != 1 || v.State != "RUNNING" {
				t.Fatalf("refresh = %+v, %v", v, err)
			}
			if spec, ok := projInEstate(s, id); !ok || spec[targets.SpecProject] != nil {
				t.Fatalf("the refreshed estate's spec = %v, %t", spec, ok)
			}
			if ls, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{}); err != nil || len(ls) != 1 || ls[0].ID != id {
				t.Fatalf("leases = %+v, %v", ls, err)
			}
			if v, err = r.svc.EndLeaseByOwner(r.ctx, id, projOwner, "done"); err != nil || v.State != "ENDING" {
				t.Fatalf("end = %+v, %v", v, err)
			}
		})
	}
}

// A queued lease that gets a project waits for a target that can, like one created with it.
func TestProjectANewSpecOfAQueuedLeaseIsPlacedByTheRule(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.projOld("WORKSPACE", "1")
	if _, err := r.svc.ReplaceLeaseSpec(r.ctx, id, projOwner, projSpec(projID)); err != nil {
		t.Fatalf("replace: %v", err)
	}
	r.projTarget("old", projNone)
	r.projPass()
	r.wantQueued(id, "waits for a target with projectSessions (connected: old=no)")
}

// A runner that took over between the grant and the start is not told of the lease.
func TestProjectAGrantedLeaseIsKeptFromARunnerThatCannot(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab, _ := r.projTarget("lab", projCaps)
	id := r.projCreate(projIn("WORKSPACE", "1", projSpec(projID)))
	plain := r.projOld("WORKSPACE", "2")
	r.projPass()
	r.wantGranted(id, lab)
	s := r.projConnect(lab, projNone)
	if _, ok := projInEstate(s, id); ok {
		t.Fatal("a runner without projectSessions was sent a new lease with a project")
	}
	if _, ok := projInEstate(s, plain); !ok {
		t.Fatal("the other lease is missing")
	}
	if s = r.projConnect(lab, projCaps); s.last(protocol.TypeEstate) == nil {
		t.Fatal("no estate")
	}
	if _, ok := projInEstate(s, id); !ok {
		t.Fatal("a runner with projectSessions was not sent the lease")
	}
}

func TestProjectABadOrMisplacedProjectIsRefused(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	refused := func(what string, in targets.CreateLeaseInput) {
		t.Helper()
		_, err := r.svc.CreateLease(r.ctx, projOwner, in)
		if err == nil {
			t.Fatalf("%s was accepted", what)
		}
		leaseWant(t, err, 400, "")
		if !strings.Contains(err.Error(), "spec.project") {
			t.Errorf("%s: %v does not name spec.project", what, err)
		}
	}
	for _, bad := range []any{"", " ", "-p", "a/b", "../p", "a.b", "p\n", strings.Repeat("p", 65), 7, true, map[string]any{"id": "p"}} {
		raw, _ := json.Marshal(bad)
		refused(string(raw), projIn("WORKSPACE", "bad", projSpec(bad)))
	}
	release := leaseReleaseIn("rel-rr-1-a", "rel-rr-1", 0)
	release.Spec = projSpec(projID)
	refused("a RELEASE lease", release)
	build := leaseReleaseIn("rel-rr-1-b", "rel-rr-1", 100)
	build.SlotType, build.Spec, build.ImageBuild = "IMAGE_BUILD", projSpec(projID), map[string]any{"dockerfile": "Dockerfile"}
	refused("an IMAGE_BUILD lease", build)
	_, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, projSpec(projID))
	leaseWant(t, err, 400, "")

	r.projCreate(projIn("WORKSPACE", "longest", projSpec(strings.Repeat("p", 64))))
}
