package targets_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The allocation pass against the database (TargetAllocation): growths, release isolation, purged
// and lost volumes, a run's queue position, the capacity read and the estate frame a runner is sent.

const allocRelImage = "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"

type allocLeaseSpec struct {
	slot, owner, ownerRef, state string
	workKey, target, pin, role   *string
	repository, project          *string
	spec                         string
	releaseMB                    *int32
	priority                     int32
	adopt, imageBuild            []byte
	askedAgo                     time.Duration
}

func (f *offlineFleet) allocLease(in allocLeaseSpec) string {
	f.t.Helper()
	id := ids.New().String()
	if in.spec == "" {
		in.spec = `{"image":"` + allocRelImage + `"}`
	}
	if in.askedAgo == 0 {
		in.askedAgo = time.Minute
	}
	asked := time.Now().UTC().Add(-in.askedAgo)
	if _, err := f.q.CreateLease(f.ctx, store.CreateLeaseParams{
		ID: id, SlotType: in.slot, OwnerApp: in.owner, OwnerRef: in.ownerRef, WorkKey: in.workKey,
		State: in.state, TargetID: in.target, PinTargetID: in.pin, ReleaseMemory: in.releaseMB, RequestedAt: asked,
		Role: in.role, Repository: in.repository, ProjectID: in.project, Priority: in.priority,
		Adopt: in.adopt, ImageBuild: in.imageBuild, Spec: []byte(in.spec), SpecHash: ptrStr("h-" + in.ownerRef),
	}); err != nil {
		f.t.Fatalf("create lease %s: %v", in.ownerRef, err)
	}
	if in.target != nil && in.state != "QUEUED" {
		if _, err := f.pool.Exec(f.ctx, "update lease set granted_at=$2, started_at=$2 where id=$1", id, asked); err != nil {
			f.t.Fatalf("start lease %s: %v", in.ownerRef, err)
		}
	}
	return id
}

func (f *offlineFleet) allocExec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *offlineFleet) allocVolume(workKey, targetID string, peak int32) {
	f.t.Helper()
	if _, err := f.q.CreateWorkVolume(f.ctx, store.CreateWorkVolumeParams{
		OwnerApp: admitRelease, WorkKey: workKey, TargetID: targetID, VolumeName: targets.WorkVolumeName(workKey, targetID),
		CreatedAt: time.Now().UTC().Add(-time.Hour), PeakReleaseMemory: peak,
	}); err != nil {
		f.t.Fatalf("volume %s: %v", workKey, err)
	}
}

func (f *offlineFleet) allocPass() {
	f.t.Helper()
	if _, err := f.svc.Pass(f.ctx); err != nil {
		f.t.Fatalf("pass: %v", err)
	}
}

func allocI32(v int32) *int32 { return &v }

func TestAllocAGrowthIsGrantedWhenItFitsAndSaysWhyWhenItDoesNot(t *testing.T) {
	f := newOfflineFleet(t)
	wk := "rel-qits-rr-1"
	f.allocVolume(wk, f.lab, 0)
	grows := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "rel-qits-rr-1-c1", state: "RUNNING", workKey: &wk, target: &f.lab, releaseMB: allocI32(0)})
	f.allocExec("update lease set release_memory_requested=6000, release_memory_requested_at=now() where id=$1", grows)
	f.allocPass()
	got := f.leaseRow(grows)
	if got.ReleaseMemory == nil || *got.ReleaseMemory != 6000 || got.ReleaseMemoryRequested != nil || got.MemoryGeneration != 1 {
		t.Fatalf("grown %+v", got)
	}
	vol, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: wk})
	if err != nil || vol.PeakReleaseMemory != 6000 {
		t.Fatalf("the run's peak is learned: %d %v", vol.PeakReleaseMemory, err)
	}

	// A growth beyond what the target offers never fits there.
	f.allocExec("update lease set release_memory_requested=20000, release_memory_requested_at=now() where id=$1", grows)
	f.allocPass()
	if got := f.leaseRow(grows); got.Detail == nil || *got.Detail != "waits to grow to 20000 MB of release memory: target lab offers 16000 MB of release memory: it never fits there; raise the target's release memory" {
		t.Fatalf("never fits: %v", got.Detail)
	}

	// A growth that fits the offer but not what is free now waits and says so.
	other := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "other", state: "RUNNING", target: &f.lab, releaseMB: allocI32(8000)})
	_ = other
	f.allocExec("update lease set release_memory_requested=9000, release_memory_requested_at=now() where id=$1", grows)
	f.allocPass()
	if got := f.leaseRow(grows); got.Detail == nil || !strings.HasPrefix(*got.Detail, "waits to grow to 9000 MB of release memory: target lab has ") {
		t.Fatalf("waits: %v", got.Detail)
	}

	// The capacity read counts a growth that fits the offer and leaves out one that never does.
	c, err := f.svc.Capacity(f.ctx, targets.SlotRelease)
	if err != nil || c.SlotType.String() != "RELEASE" || len(c.Targets) != 2 {
		t.Fatalf("capacity %+v %v", c, err)
	}
	for _, e := range c.Targets {
		if e.ID == f.lab && (e.Held != 6000+8000 || e.Grantable != 0) {
			t.Fatalf("lab %+v", e)
		}
	}
}

func TestAllocAReleaseLeaseWithAMountPolicyWaitsForIsolation(t *testing.T) {
	f := newOfflineFleet(t)
	isolated := `{"image":"` + allocRelImage + `","mountPolicy":"GIT_READ_ONLY"}`
	pinned := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "pinned", state: "QUEUED", pin: &f.lab, spec: isolated, releaseMB: allocI32(0)})
	unpinned := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "unpinned", state: "QUEUED", spec: isolated, releaseMB: allocI32(0)})
	wk := "rel-qits-rr-2"
	f.allocVolume(wk, f.lab2, 0)
	onVolume := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "vol", state: "QUEUED", workKey: &wk, spec: isolated, releaseMB: allocI32(0)})
	f.allocPass()
	if d := f.leaseRow(pinned).Detail; d == nil || *d != "target lab: "+targets.WaitsForIsolation {
		t.Fatalf("pinned %v", d)
	}
	if d := f.leaseRow(unpinned).Detail; d == nil || !strings.HasSuffix(*d, ": "+targets.WaitsForIsolation) {
		t.Fatalf("unpinned %v", d)
	}
	if d := f.leaseRow(onVolume).Detail; d == nil || *d != "target lab-2: "+targets.WaitsForIsolation {
		t.Fatalf("on its volume's target %v", d)
	}
	// A second pass changes no detail, so it publishes no lease change (other events, such as a
	// background target refresh, may still arrive and are not this test's).
	before := len(f.allocEvents("TargetLeaseChanged"))
	f.allocPass()
	if got := len(f.allocEvents("TargetLeaseChanged")); got != before {
		t.Fatalf("an unchanged wait publishes nothing: %d lease changes, was %d", got, before)
	}
	// Once every release target supports it, the leases are placed.
	f.allocExec(`update target set capabilities='{"releaseIsolation":true}'::jsonb`)
	f.allocPass()
	for _, id := range []string{pinned, unpinned, onVolume} {
		if got := f.leaseRow(id); got.State != "GRANTED" {
			t.Fatalf("%s: %s %v", id, got.State, got.Detail)
		}
	}
	if got := f.leaseRow(onVolume); *got.TargetID != f.lab2 {
		t.Fatal("placed on its volume's target")
	}
}

func TestAllocALeaseWhoseVolumeIsPurgedOrLostWaitsAndSaysWhy(t *testing.T) {
	f := newOfflineFleet(t)
	purging, lost := "rel-qits-rr-3", "rel-qits-rr-4"
	f.allocVolume(purging, f.lab, 0)
	f.allocVolume(lost, f.lab, 0)
	f.allocExec("update work_volume set purge_requested_at=now() where work_key=$1", purging)
	f.allocExec("update work_volume set lost_at=now(), lost_detail='gone' where work_key=$1", lost)
	isolated := `{"image":"` + allocRelImage + `","mountPolicy":"GIT_READ_ONLY"}`
	a := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "a", state: "QUEUED", workKey: &purging, spec: isolated, releaseMB: allocI32(0)})
	b := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "b", state: "QUEUED", workKey: &lost, releaseMB: allocI32(0)})
	f.allocExec(`update target set capabilities='{"releaseIsolation":true}'::jsonb`)
	f.allocPass()
	if d := f.leaseRow(a).Detail; d == nil || *d != targets.VolumePurgingDetail {
		t.Fatalf("purging %v", d)
	}
	if d := f.leaseRow(b).Detail; d == nil || *d != targets.VolumeLostDetail {
		t.Fatalf("lost %v", d)
	}
	// The capacity read leaves them out.
	c, err := f.svc.Capacity(f.ctx, targets.SlotRelease)
	if err != nil || c.Queued != 2 || c.Grantable != 32000 {
		t.Fatalf("capacity %+v %v", c, err)
	}
}

func TestAllocAGrantMakesItsVolumeKeepingItsQueuePositionAndAdoptedName(t *testing.T) {
	f := newOfflineFleet(t)
	wk, adopted := "rel-qits-rr-5", "rel-qits-rr-6"
	first := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Microsecond)
	if err := f.q.UpsertReleaseRequestPeak(f.ctx, store.UpsertReleaseRequestPeakParams{
		OwnerApp: admitRelease, WorkKey: wk, TargetID: f.lab, PeakReleaseMemory: 3000, PurgedAt: time.Now().UTC(), RunStartedAt: &first,
	}); err != nil {
		t.Fatal(err)
	}
	a := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "a", state: "QUEUED", workKey: &wk, pin: &f.lab, releaseMB: allocI32(0)})
	b := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "b", state: "QUEUED", workKey: &adopted, pin: &f.lab2, releaseMB: allocI32(0), adopt: []byte(`{"volume":"old-volume-name"}`)})
	plain := "plain-work"
	c := f.allocLease(allocLeaseSpec{slot: "DESK", owner: "qits-projects", ownerRef: "c", state: "QUEUED", workKey: &plain})
	repo := "qits-system-goservice"
	d := f.allocLease(allocLeaseSpec{slot: "IMAGE_BUILD", owner: admitRelease, ownerRef: "d", state: "QUEUED", workKey: ptrStr("rel-qits-rr-7"), repository: &repo, releaseMB: allocI32(1000),
		imageBuild: []byte(`{"repository":"qits-system-goservice","dockerfile":"Dockerfile"}`)})
	f.allocExec(`update target set login_claude='PRESENT'`)
	f.allocPass()
	for _, id := range []string{a, b, c, d} {
		if got := f.leaseRow(id); got.State != "GRANTED" {
			t.Fatalf("%s: %s %v", id, got.State, got.Detail)
		}
	}
	vol, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: wk})
	if err != nil || vol.RunStartedAt == nil || !vol.RunStartedAt.Equal(first) {
		t.Fatalf("the queue position is kept: %+v %v", vol.RunStartedAt, err)
	}
	vol, err = f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: adopted})
	if err != nil || vol.VolumeName != "old-volume-name" {
		t.Fatalf("the adopted name: %+v %v", vol, err)
	}
	if _, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: "qits-projects", WorkKey: plain}); err != nil {
		t.Fatalf("a plain work key gets a volume: %v", err)
	}
	if _, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: "rel-qits-rr-7"}); err == nil {
		t.Fatal("an image build from git takes no volume")
	}
	if targets.WorkVolumeName("k", "short") != "qits-system-runner-work-k-short" {
		t.Fatal("a short target id is kept whole")
	}
}

func TestAllocAPreparerIsOrderedByTheOldestRunOnItsTarget(t *testing.T) {
	f := newOfflineFleet(t)
	// lab holds two runs: an older one at priority 3, its image build proceeding, and a newer one.
	older, newer := "rel-qits-rr-8", "rel-qits-rr-9"
	f.allocVolume(older, f.lab, 7000)
	f.allocVolume(newer, f.lab, 0)
	f.allocExec("update work_volume set run_started_at=now() - interval '2 hours' where work_key=$1", older)
	f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "o-c1", state: "RUNNING", workKey: &older, target: &f.lab, releaseMB: allocI32(0), priority: 3})
	f.allocLease(allocLeaseSpec{slot: "IMAGE_BUILD", owner: admitRelease, ownerRef: "o-ib", state: "RUNNING", workKey: &older, target: &f.lab, releaseMB: allocI32(2000), priority: 3,
		imageBuild: []byte(`{"repository":"qits-ci-service","dockerfile":"Dockerfile"}`)})
	f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "n-c1", state: "RUNNING", workKey: &newer, target: &f.lab, releaseMB: allocI32(0)})
	// The preparer's growth on lab is ordered as the oldest run there, at its priority.
	prep := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "prep", state: "RUNNING", target: &f.lab, role: ptrStr("PREPARER"), releaseMB: allocI32(0)})
	f.allocExec("update lease set release_memory_requested=1000, release_memory_requested_at=now() where id=$1", prep)
	// A newer run's growth asks for more than is left after what the older run keeps.
	grows := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "n-c2", state: "RUNNING", workKey: &newer, target: &f.lab, releaseMB: allocI32(0)})
	f.allocExec("update lease set release_memory_requested=12000, release_memory_requested_at=now() where id=$1", grows)
	f.allocPass()
	if got := f.leaseRow(prep); got.ReleaseMemory == nil || *got.ReleaseMemory != 1000 {
		t.Fatalf("the preparer grows: %+v %v", got.ReleaseMemory, got.Detail)
	}
	if got := f.leaseRow(grows); got.ReleaseMemoryRequested == nil || got.Detail == nil || !strings.Contains(*got.Detail, "go first to what was asked before") {
		t.Fatalf("the newer run waits behind what the older keeps: %v", got.Detail)
	}
}

func TestAllocTheCapacityReadOfASlotType(t *testing.T) {
	f := newOfflineFleet(t)
	f.allocExec(`update target set login_claude='PRESENT', max_desk=2`)
	f.allocLease(allocLeaseSpec{slot: "DESK", owner: "qits-projects", ownerRef: "running", state: "RUNNING", target: &f.lab, spec: `{"image":"x","limits":{"memory":"2g"}}`})
	f.allocLease(allocLeaseSpec{slot: "DESK", owner: "qits-projects", ownerRef: "queued", state: "QUEUED", pin: &f.lab})
	c, err := f.svc.Capacity(f.ctx, targets.SlotDesk)
	if err != nil {
		t.Fatal(err)
	}
	if c.SlotType.String() != "DESK" || c.Held != 1 || c.Queued != 1 || c.Grantable != 2 {
		t.Fatalf("capacity %+v", c)
	}
	for _, e := range c.Targets {
		if e.ID == f.lab && (e.Held != 1 || e.Grantable != 0 || e.Detail == nil || *e.Detail != "target lab runs its maximum of 2 desk lease(s)") {
			t.Fatalf("lab %+v", e)
		}
	}
}

func TestAllocTheEstateCarriesEachLeaseAsItsRunnerRunsIt(t *testing.T) {
	f := newOfflineFleet(t)
	wk := "rel-qits-rr-10"
	f.allocVolume(wk, f.lab, 0)
	project, repo := ids.New().String(), "qits-ci-service"
	running := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "c1", state: "RUNNING", workKey: &wk, target: &f.lab, releaseMB: allocI32(0),
		role: ptrStr("PREPARER"), adopt: []byte(`{"container":"c"}`)})
	f.allocExec("update lease set generation=3 where id=$1", running)
	build := f.allocLease(allocLeaseSpec{slot: "IMAGE_BUILD", owner: admitRelease, ownerRef: "ib", state: "GRANTED", workKey: ptrStr("rel-qits-rr-11"), target: &f.lab, releaseMB: allocI32(1000),
		repository: &repo, project: &project, imageBuild: []byte(`{"repository":"qits-ci-service","dockerfile":"Dockerfile"}`)})
	ending := f.allocLease(allocLeaseSpec{slot: "DESK", owner: "qits-projects", ownerRef: "e", state: "ENDING", target: &f.lab})
	f.allocLease(allocLeaseSpec{slot: "DESK", owner: "qits-projects", ownerRef: "q", state: "QUEUED", target: &f.lab})
	// A purging and a lost volume are purged; a name a held row names is never purged.
	f.allocVolume("rel-qits-rr-12", f.lab, 0)
	f.allocExec("update work_volume set purge_requested_at=now() where work_key='rel-qits-rr-12'")
	f.allocExec(`insert into lost_work_volume (target_id, volume_name, owner_app, work_key, lost_at) values ($1, $2, $3, $4, now()), ($1, 'lost-elsewhere', $3, 'rel-x', now())`,
		f.lab, targets.WorkVolumeName(wk, f.lab), admitRelease, wk)
	if _, err := f.q.UpsertWarmImage(f.ctx, store.UpsertWarmImageParams{SlotType: "DESK", PackageName: "qits/project-agent", Version: "2026.1", Image: "registry/qits/project-agent:2026.1", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.UpsertWarmImage(f.ctx, store.UpsertWarmImageParams{SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: "2026.1", Image: "registry/qits/workspace:2026.1", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	f.allocExec("update target set max_workspace=0 where id=$1", f.lab)

	frame, err := f.svc.EstateOf(f.ctx, f.lab)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, l := range frame["leases"].([]map[string]any) {
		byID[l["leaseId"].(string)] = l
	}
	if len(byID) != 3 {
		t.Fatalf("the queued lease is not in the estate: %v", byID)
	}
	r := byID[running]
	if r["desired"] != "RUNNING" || r["role"] != "PREPARER" || fmt.Sprint(r["generation"]) != "3" || r["workVolume"] != wk || r["memory"] != "128m" {
		t.Fatalf("running %v", r)
	}
	b := byID[build]
	if b["workVolume"] != nil || b["repository"].(map[string]any)["projectId"] != project || b["imageBuild"] == nil {
		t.Fatalf("image build %v", b)
	}
	if byID[ending]["desired"] != "ENDED" {
		t.Fatalf("ending %v", byID[ending])
	}
	purges := frame["purges"].([]string)
	if len(purges) != 2 || !allocContains(purges, "lost-elsewhere") || allocContains(purges, targets.WorkVolumeName(wk, f.lab)) {
		t.Fatalf("purges %v", purges)
	}
	if wi, _ := frame["warmImages"].([]string); len(wi) != 1 || wi[0] != "registry/qits/workspace:2026.1" {
		t.Fatalf("the workspace image is warmed for reserved leases alone, the retired DESK row's never: %v", frame["warmImages"])
	}
	f.allocExec("update target set max_desk=0 where id=$1", f.lab)
	if frame, err = f.svc.EstateOf(f.ctx, f.lab); err != nil {
		t.Fatal(err)
	}
	if wi, _ := frame["warmImages"].([]string); len(wi) != 0 {
		t.Fatalf("a target that can run neither kind of workspace warms nothing: %v", wi)
	}
}

func allocContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestAllocAnUnplacedIsolationWaitNamesTheSameTargetEveryPass is the regression of the pass naming
// whichever release target a map visited first: with several targets that cannot isolate, the
// detail flipped from pass to pass, and each flip rewrote the lease and published a change.
func TestAllocAnUnplacedIsolationWaitNamesTheSameTargetEveryPass(t *testing.T) {
	f := newOfflineFleet(t)
	for _, name := range []string{"rack-1", "rack-2", "rack-3", "rack-4", "rack-5", "rack-6"} {
		f.target(name, 16000)
	}
	isolated := `{"image":"` + allocRelImage + `","mountPolicy":"GIT_READ_ONLY"}`
	id := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "unplaced", state: "QUEUED", spec: isolated, releaseMB: allocI32(0)})
	f.allocPass()
	before := len(f.allocEvents("TargetLeaseChanged"))
	for i := 0; i < 12; i++ {
		f.allocPass()
		// The first such target in the listed (name) order.
		if d := f.leaseRow(id).Detail; d == nil || *d != "target lab: "+targets.WaitsForIsolation {
			t.Fatalf("pass %d: %v", i, allocDeref(d))
		}
	}
	if got := len(f.allocEvents("TargetLeaseChanged")); got != before {
		t.Fatalf("an unchanged wait published %d lease change(s)", got-before)
	}
}

func allocDeref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
