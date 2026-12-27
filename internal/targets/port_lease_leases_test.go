package targets_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Leases through the service, ported from the retired Java ReleaseLeasesTest, ReleaseStepsTest,
// ReleaseIsolationTest, LeaseRaceTest, DialbackStreakTest (the owner's reason) and
// TargetLeaseResolversTest (the refresh).

func leaseReleaseIn(ownerRef, workKey string, mb int) targets.CreateLeaseInput {
	return targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: ownerRef, WorkKey: &workKey, ReleaseMemory: &mb, Spec: leaseSpec()}
}

func TestLeaseCreateLeaseRefusesAMalformedAsk(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	noIsolation := r.target("old", 8000)
	r.exec(`update target set capabilities='{"releaseIsolation":false}' where id=$1`, noIsolation)
	project := "11111111-1111-4111-8111-111111111111"
	wk := "rel-rr-3"
	mb := 100
	spec := leaseSpec()
	withSpec := func(in targets.CreateLeaseInput) targets.CreateLeaseInput {
		if in.Spec == nil {
			in.Spec = spec
		}
		return in
	}
	cases := []struct {
		name   string
		in     targets.CreateLeaseInput
		status int
		code   string
	}{
		{"no slot type", targets.CreateLeaseInput{OwnerRef: "x"}, 400, ""},
		{"a CI slot type", targets.CreateLeaseInput{SlotType: "CI", OwnerRef: "x"}, 400, ""},
		{"no owner ref", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: " "}, 400, ""},
		{"a long owner ref", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: strings.Repeat("r", targets.OwnerRefMax+1)}, 400, ""},
		{"a bad work key", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", WorkKey: leasePtr("-bad")}, 400, ""},
		{"memory on a workspace", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", ReleaseMemory: &mb}, 400, ""},
		{"a release without memory", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk}, 400, ""},
		{"negative memory", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: leasePtr(-1)}, 400, ""},
		{"a release without a work key", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", ReleaseMemory: &mb}, 400, ""},
		{"a release work key without rel-", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: leasePtr("rr-3"), ReleaseMemory: &mb}, 400, syserr.NotAReleaseWorkKey},
		{"a bare rel- work key", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: leasePtr("rel-"), ReleaseMemory: &mb}, 400, syserr.NotAReleaseWorkKey},
		{"a repository on a workspace", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", ProjectID: &project, Repository: &targets.RepositoryInput{ProjectID: project, Name: "qits"}}, 400, ""},
		{"a repository of another project", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: &mb, ProjectID: &project, Repository: &targets.RepositoryInput{ProjectID: "22222222-2222-4222-8222-222222222222", Name: "qits"}}, 403, syserr.RepositoryNotInProject},
		{"a repository of a lease without a project", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: &mb, Repository: &targets.RepositoryInput{ProjectID: project, Name: "qits"}}, 403, syserr.RepositoryNotInProject},
		{"an image build on a release", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: &mb, ImageBuild: map[string]any{"dockerfile": "Dockerfile"}}, 400, ""},
		{"an image build lease without one", targets.CreateLeaseInput{SlotType: "IMAGE_BUILD", OwnerRef: "x", WorkKey: &wk}, 400, ""},
		{"an adopt of a bad name", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", WorkKey: leasePtr("ws-1"), Adopt: map[string]string{"container": "a b", "volume": "v"}}, 400, ""},
		{"an adopt without a work key", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", Adopt: map[string]string{"container": "c", "volume": "v"}}, 400, ""},
		{"an unknown capability", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", Requires: []string{"gpu"}}, 400, syserr.UnknownCapability},
		{"a spec without an image", targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", Spec: map[string]any{"env": map[string]any{}}}, 400, ""},
		{"an image that is no slot image", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: &mb, Spec: map[string]any{"image": "docker.io/library/alpine:3"}}, 400, ""},
		{"a mount policy on a runner without isolation", targets.CreateLeaseInput{SlotType: "RELEASE", OwnerRef: "x", WorkKey: &wk, ReleaseMemory: &mb, PinTargetID: &noIsolation,
			Spec: map[string]any{"image": leaseImage, "mountPolicy": "GIT_READ_ONLY"}}, 409, syserr.ReleaseIsolationUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := r.svc.CreateLease(r.ctx, leaseRelease, withSpec(c.in))
			leaseWant(t, err, c.status, c.code)
		})
	}
	for _, name := range []string{"a/b", "qits.git", "..", ".hidden", "", "a b"} {
		in := leaseReleaseIn("rel-rr-8-d", "rel-rr-8", 0)
		in.ProjectID = &project
		in.Repository = &targets.RepositoryInput{ProjectID: project, Name: name}
		_, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
		leaseWant(t, err, 400, "")
	}
	if rows, _ := r.svc.ListLeases(r.ctx, targets.LeaseFilter{}); len(rows) != 0 {
		t.Fatalf("refused asks stored %d leases", len(rows))
	}
}

// aReleaseLeaseNamesARepositoryOfItsOwnProjectAndTheEstateCarriesIt (ReleaseLeasesTest).
func TestLeaseAReleaseLeaseNamesARepositoryOfItsOwnProjectAndTheEstateCarriesIt(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	s := r.connect(lab)
	if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-9", nil, false, nil); err != nil {
		t.Fatalf("hold: %v", err)
	}
	project := "11111111-1111-4111-8111-111111111111"
	in := leaseReleaseIn("rel-rr-9-checkout", "rel-rr-9", 0)
	in.ProjectID = &project
	in.Repository = &targets.RepositoryInput{ProjectID: project, Name: "qits-ci-service"}
	in.Requires = []string{"kvm"}
	r.exec(`update target set capabilities='{"kvm":true,"releaseIsolation":true}' where id=$1`, lab)
	v, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if v.Repository == nil || *v.Repository != "qits-ci-service" || *r.leaseRow(v.ID).ProjectID != project || v.State != "QUEUED" ||
		memoryLimit(v) != "128m" {
		t.Fatalf("created = %+v", v)
	}
	if _, err := r.svc.Pass(r.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	leaseEventually(t, "an estate carrying the repository", func() bool {
		for _, f := range s.typed(protocol.TypeEstate) {
			for _, l := range f["leases"].([]map[string]any) {
				if l["leaseId"] == v.ID {
					repo, _ := l["repository"].(map[string]any)
					return repo["name"] == "qits-ci-service" && repo["projectId"] == project
				}
			}
		}
		return false
	})

	// The same owner ref again while it lives: 409.
	_, err = r.svc.CreateLease(r.ctx, leaseRelease, in)
	leaseWant(t, err, 409, syserr.LeaseExists)

	// Read, filtered and unfiltered.
	got, err := r.svc.GetLeaseView(r.ctx, v.ID)
	if err != nil || got.ID != v.ID {
		t.Fatalf("get = %+v, %v", got, err)
	}
	_, err = r.svc.GetLeaseView(r.ctx, "nope")
	leaseWant(t, err, 404, "")
	_, err = r.svc.GetLeaseView(r.ctx, "00000000-0000-4000-8000-000000000999")
	leaseWant(t, err, 404, "")
	slot := "RELEASE"
	if rows, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{SlotType: &slot, TargetID: &lab, OwnerApp: leasePtr(leaseRelease)}); err != nil || len(rows) != 1 {
		t.Fatalf("filtered = %d, %v", len(rows), err)
	}
	_, err = r.svc.ListLeases(r.ctx, targets.LeaseFilter{TargetID: leasePtr("lab")})
	leaseWant(t, err, 400, "")
}

// anImageBuildLeaseThatNamesNoMemoryTakesTheDefault, and the build from the git host (qits-3760).
func TestLeaseAnImageBuildLeaseTakesTheDefaultMemoryAndABuildFromGitNamesItsCommit(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	project := "11111111-1111-4111-8111-111111111111"
	wk := "rel-rr-img"
	build := func(ref string, ib map[string]any, env map[string]any, mb *int) (targets.LeaseView, error) {
		spec := leaseSpec()
		if env != nil {
			spec["env"] = env
		}
		return r.svc.CreateLease(r.ctx, leaseRelease, targets.CreateLeaseInput{
			SlotType: "IMAGE_BUILD", OwnerRef: ref, WorkKey: &wk, ProjectID: &project, ReleaseMemory: mb,
			Repository: &targets.RepositoryInput{ProjectID: project, Name: "qits-ci-service"},
			ImageBuild: ib, Spec: spec,
		})
	}
	goodEnv := map[string]any{
		"QITS_IMAGE_BUILD_GIT_URL":   "https://githost.qits.wohlben.eu/qits/qits-ci-service.git",
		"QITS_IMAGE_BUILD_GIT_SHA":   strings.Repeat("a", 40),
		"QITS_IMAGE_BUILD_GIT_TOKEN": "t0k",
	}
	_, err := build("b-1", map[string]any{"worktree": "/w"}, goodEnv, nil)
	leaseWant(t, err, 400, "")
	_, err = build("b-2", map[string]any{"outputDir": "out"}, goodEnv, nil)
	leaseWant(t, err, 400, "")
	_, err = build("b-3", map[string]any{"dockerfile": "Dockerfile"}, map[string]any{"QITS_IMAGE_BUILD_GIT_URL": "http://x"}, nil)
	leaseWant(t, err, 400, "")

	v, err := build("b-4", map[string]any{"dockerfile": "Dockerfile"}, goodEnv, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if v.ReleaseMemory == nil || *v.ReleaseMemory != 4000 || v.ImageBuild == nil || memoryLimit(v) != r.cfg.Targets.ReleaseCheckoutMemory {
		t.Fatalf("default image build = %+v", v)
	}
	v, err = build("b-5", map[string]any{"dockerfile": "Dockerfile"}, goodEnv, leasePtr(2500))
	if err != nil || *v.ReleaseMemory != 2500 {
		t.Fatalf("sized image build = %+v, %v", v.ReleaseMemory, err)
	}
}

// A lease asked for a volume that was lost is refused until the volume is purged (qits-3962), and
// an adopted volume is recorded with its lease.
func TestLeaseALeaseOfALostVolumeIsRefusedAndAnAdoptIsKept(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	r.connect(lab)
	if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-lost", nil, false, nil); err != nil {
		t.Fatalf("hold: %v", err)
	}
	r.exec("update work_volume set lost_at=now(), lost_detail='target lab offline' where work_key='rel-rr-lost'")
	_, err := r.svc.CreateLease(r.ctx, leaseRelease, leaseReleaseIn("rel-rr-lost-1", "rel-rr-lost", 0))
	leaseWant(t, err, 409, syserr.WorkVolumeLost)

	v, err := r.svc.CreateLease(r.ctx, "qits-workspaces", targets.CreateLeaseInput{
		SlotType: "WORKSPACE", OwnerRef: "ws-1", WorkKey: leasePtr("ws-1"),
		Adopt: map[string]string{"container": "old-ws", "volume": "old-vol"},
		Spec:  map[string]any{"image": "registry.qits.wohlben.eu/qits/workspace:1", "project": "p-1"},
	})
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if a := object(v.Adopt); a["container"] != "old-ws" || a["volume"] != "old-vol" {
		t.Fatalf("adopt = %v", v.Adopt)
	}
}

// reRankingALeaseMovesTheWholeRequestAndNeverMakesALease (ReleaseLeasesTest).
func TestLeaseReRankingALeaseMovesTheWholeRequest(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	mk := func(ref, wk string, mb int) string {
		v, err := r.svc.CreateLease(r.ctx, leaseRelease, leaseReleaseIn(ref, wk, mb))
		if err != nil {
			t.Fatalf("create %s: %v", ref, err)
		}
		return v.ID
	}
	container := mk("rel-rr-7-c1", "rel-rr-7", 0)
	image := mk("rel-rr-7-img", "rel-rr-7", 100)
	other := mk("rel-rr-8-c1", "rel-rr-8", 0)

	v, err := r.svc.ReprioritizeLease(r.ctx, container, leaseRelease, leasePtr(5))
	if err != nil || v.Priority != 5 {
		t.Fatalf("re-rank = %+v, %v", v.Priority, err)
	}
	if r.leaseRow(image).Priority != 5 || r.leaseRow(other).Priority != 0 {
		t.Fatal("the re-rank did not move exactly the request")
	}
	if _, err := r.svc.ReprioritizeLease(r.ctx, image, leaseRelease, leasePtr(0)); err != nil || r.leaseRow(container).Priority != 0 {
		t.Fatalf("re-rank back: %v", err)
	}
	_, err = r.svc.ReprioritizeLease(r.ctx, other, "qits-ci", leasePtr(5))
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.ReprioritizeLease(r.ctx, other, leaseRelease, nil)
	leaseWant(t, err, 400, "")
	if _, err := r.svc.EndLeaseByOwner(r.ctx, other, leaseRelease, ""); err != nil {
		t.Fatalf("end: %v", err)
	}
	_, err = r.svc.ReprioritizeLease(r.ctx, other, leaseRelease, leasePtr(5))
	leaseWant(t, err, 404, "")
	_, err = r.svc.ReprioritizeLease(r.ctx, "00000000-0000-4000-8000-000000000999", leaseRelease, leasePtr(5))
	leaseWant(t, err, 404, "")

	// A workspace is not release work; a preparer is ranked on its own.
	ws := r.lease("WORKSPACE", leaseRelease, "ws-1", nil, nil, "QUEUED")
	_, err = r.svc.ReprioritizeLease(r.ctx, ws, leaseRelease, leasePtr(3))
	leaseWant(t, err, 409, syserr.NotAReleaseLease)
	solo := r.lease("RELEASE", leaseRelease, "solo", leasePtr("other-key"), nil, "QUEUED")
	if v, err := r.svc.ReprioritizeLease(r.ctx, solo, leaseRelease, leasePtr(3)); err != nil || v.Priority != 3 {
		t.Fatalf("a lease outside a request = %+v, %v", v.Priority, err)
	}
	if v, err := r.svc.ReprioritizeLease(r.ctx, solo, leaseRelease, leasePtr(3)); err != nil || v.Priority != 3 {
		t.Fatalf("the same rank again = %+v, %v", v.Priority, err)
	}
}

// aResizeIsRefusedWhereItMeansNothing / aQueuedLeaseIsSimplyAskedForTheNewSize (ReleaseExecTest).
func TestLeaseAResizeIsRefusedWhereItMeansNothing(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 4000)
	queued, err := r.svc.CreateLease(r.ctx, leaseRelease, leaseReleaseIn("rel-rr-1-a", "rel-rr-1", 100))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, err = r.svc.ResizeLease(r.ctx, queued.ID, leaseRelease, nil)
	leaseWant(t, err, 400, "")
	_, err = r.svc.ResizeLease(r.ctx, queued.ID, leaseRelease, leasePtr(-1))
	leaseWant(t, err, 400, "")
	_, err = r.svc.ResizeLease(r.ctx, queued.ID, "qits-ci", leasePtr(10))
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.ResizeLease(r.ctx, "nope", leaseRelease, leasePtr(10))
	leaseWant(t, err, 404, "")

	v, err := r.svc.ResizeLease(r.ctx, queued.ID, leaseRelease, leasePtr(700))
	if err != nil || *v.ReleaseMemory != 700 || memoryLimit(v) != "700m" || *v.SpecHash == *queued.SpecHash {
		t.Fatalf("queued resize = %+v, %v", v, err)
	}

	ws := r.lease("WORKSPACE", leaseRelease, "ws-1", nil, nil, "QUEUED")
	_, err = r.svc.ResizeLease(r.ctx, ws, leaseRelease, leasePtr(10))
	leaseWant(t, err, 409, syserr.NotAReleaseLease)
	wk := "rel-rr-2"
	exited := r.lease("RELEASE", leaseRelease, "rel-rr-2-x", &wk, &lab, "EXITED")
	_, err = r.svc.ResizeLease(r.ctx, exited, leaseRelease, leasePtr(10))
	leaseWant(t, err, 409, syserr.LeaseNotRunning)

	// A running lease asked to grow past what its target offers never fits there.
	running := r.lease("RELEASE", leaseRelease, "rel-rr-2-run", &wk, &lab, "RUNNING")
	_, err = r.svc.ResizeLease(r.ctx, running, leaseRelease, leasePtr(5000))
	leaseWant(t, err, 409, syserr.ReleaseMemoryNeverFits)
	// Growing within the offer but past what it holds waits as asked; asked again it is kept.
	v, err = r.svc.ResizeLease(r.ctx, running, leaseRelease, leasePtr(3000))
	if err != nil || v.ReleaseMemoryRequested == nil || *v.ReleaseMemoryRequested != 3000 {
		t.Fatalf("growth = %+v, %v", v.ReleaseMemoryRequested, err)
	}
	if v, err = r.svc.ResizeLease(r.ctx, running, leaseRelease, leasePtr(3500)); err != nil || *v.ReleaseMemoryRequested != 3500 {
		t.Fatalf("a second growth = %+v, %v", v.ReleaseMemoryRequested, err)
	}
	// A shrink applies at once and drops the waiting growth.
	r.exec("update lease set detail='waits to grow: no room' where id=$1", running)
	v, err = r.svc.ResizeLease(r.ctx, running, leaseRelease, leasePtr(500))
	if err != nil || *v.ReleaseMemory != 500 || v.ReleaseMemoryRequested != nil || v.Detail != nil {
		t.Fatalf("shrink = %+v, %v", v, err)
	}
}

func TestLeaseReplaceLeaseSpecRollsTheSpecAndKeepsItsRequires(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	s := r.connect(lab)
	r.exec(`update target set capabilities='{"kvm":true,"releaseIsolation":true}' where id=$1`, lab)
	in := leaseReleaseIn("rel-rr-1-a", "rel-rr-1", 100)
	in.Requires = []string{"kvm"}
	in.PinTargetID = &lab
	v, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, v.ID, "qits-ci", leaseSpec())
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, "nope", leaseRelease, leaseSpec())
	leaseWant(t, err, 404, "")
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, v.ID, leaseRelease, map[string]any{})
	leaseWant(t, err, 400, "")

	r.exec("update lease set state='RUNNING', target_id=$2, granted_at=now(), started_at=now() where id=$1", v.ID, lab)
	s.clear()
	next := leaseSpec()
	next["env"] = map[string]any{"STEP": "2"}
	rolled, err := r.svc.ReplaceLeaseSpec(r.ctx, v.ID, leaseRelease, next)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if *rolled.SpecHash == *v.SpecHash || !slices.Equal(targets.RequiresOf(r.leaseRow(v.ID).Spec), []string{"kvm"}) ||
		memoryLimit(rolled) != "100m" {
		t.Fatalf("rolled = %+v", string(rolled.Spec))
	}
	if s.last(protocol.TypeEstate) == nil {
		t.Fatal("the rolled spec was not pushed")
	}
	r.exec("update lease set state='ENDING', ending_since=now() where id=$1", v.ID)
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, v.ID, leaseRelease, next)
	leaseWant(t, err, 409, syserr.LeaseEnding)

	prep := r.lease("RELEASE", leaseRelease, "preparer-x", nil, nil, "QUEUED")
	r.exec("update lease set role=$2 where id=$1", prep, apigen.LeaseRolePreparer.String())
	_, err = r.svc.ReplaceLeaseSpec(r.ctx, prep, leaseRelease, next)
	leaseWant(t, err, 409, syserr.LeaseIsPreparer)
}

// anInventoryAndAnEndOnTheSameLeaseNeverLoseTheEnd (LeaseRaceTest) and anOwnersReasonLandsInTheLeasesDetail
// (DialbackStreakTest): an owner's end of a running lease is ENDING until its runner reports it gone.
func TestLeaseAnOwnersEndIsEndingUntilTheRunnerReportsItGone(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	running := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")

	_, err := r.svc.EndLeaseByOwner(r.ctx, running, "qits-ci", "")
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.EndLeaseByOwner(r.ctx, "nope", "qits-ci", "")
	leaseWant(t, err, 404, "")

	s.clear()
	v, err := r.svc.EndLeaseByOwner(r.ctx, running, "qits-workspaces", "  never dialled back ")
	if err != nil || v.State != "ENDING" || *v.Detail != "never dialled back" {
		t.Fatalf("end = %s %v, %v", v.State, v.Detail, err)
	}
	if s.last(protocol.TypeEstate) == nil {
		t.Fatal("the end was not pushed to the runner")
	}
	// The owner again: unchanged.
	if v, err := r.svc.EndLeaseByOwner(r.ctx, running, "qits-workspaces", ""); err != nil || v.State != "ENDING" {
		t.Fatalf("a second end = %s, %v", v.State, err)
	}
	// A report still saying RUNNING does not undo the end; the runner's next inventory without it ends it.
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: running, State: "RUNNING"}}})
	if l := r.leaseRow(running); l.State != "ENDING" {
		t.Fatalf("after a RUNNING report = %s", l.State)
	}
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Leases: []protocol.LeaseReport{{LeaseID: running, State: "ENDED"}}})
	if l := r.leaseRow(running); l.State != "ENDED" || l.EndedAt == nil {
		t.Fatalf("after an ENDED report = %s", l.State)
	}

	// A queued lease ends at once; so does one whose target is absent.
	queued := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, nil, "QUEUED")
	if v, err := r.svc.EndLeaseByOwner(r.ctx, queued, "qits-workspaces", ""); err != nil || v.State != "ENDED" || v.Detail != nil {
		t.Fatalf("queued end = %+v, %v", v, err)
	}
	gone := r.target("gone", 0)
	onGone := r.lease("WORKSPACE", "qits-workspaces", "ws-3", nil, &gone, "RUNNING")
	if v, err := r.svc.EndLeaseByOwner(r.ctx, onGone, "qits-workspaces", ""); err != nil || v.State != "ENDED" {
		t.Fatalf("end on an absent target = %s, %v", v.State, err)
	}
	ending := r.lease("WORKSPACE", "qits-workspaces", "ws-4", nil, &lab, "RUNNING")
	if _, err := r.svc.EndLeaseByOwner(r.ctx, ending, "qits-workspaces", ""); err != nil {
		t.Fatalf("end: %v", err)
	}
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{})
	if l := r.leaseRow(ending); l.State != "ENDED" {
		t.Fatalf("an ENDING lease the runner no longer reports = %s", l.State)
	}
}

func TestLeaseAnOperatorsEndIsAudited(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.connect(lab)
	op := targets.Operator{Actor: "an-operator", Roles: "qits:admin"}
	running := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")

	v, err := r.svc.EndLeaseByOperator(r.ctx, running, op, "stuck")
	if err != nil || v.State != "ENDING" || *v.Detail != "ended by an-operator: stuck" {
		t.Fatalf("operator end = %s %v, %v", v.State, v.Detail, err)
	}
	// The operator again forces it ENDED; once more is a no-op.
	if v, err := r.svc.EndLeaseByOperator(r.ctx, running, op, ""); err != nil || v.State != "ENDED" {
		t.Fatalf("operator force = %s, %v", v.State, err)
	}
	if _, err := r.svc.EndLeaseByOperator(r.ctx, running, op, ""); err != nil {
		t.Fatalf("operator noop: %v", err)
	}
	_, err = r.svc.EndLeaseByOperator(r.ctx, "00000000-0000-4000-8000-000000000999", op, "")
	leaseWant(t, err, 404, "")

	var outcomes []string
	for _, a := range r.audit(&lab) {
		if a.Operation == "LEASE_END" {
			outcomes = append(outcomes, a.Outcome)
		}
	}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, []string{"ENDED", "ENDING", "NOOP"}) {
		t.Fatalf("LEASE_END outcomes = %v", outcomes)
	}
	if n := r.auditOutcomes("LEASE_END", "NOT_FOUND"); n != 1 {
		t.Fatalf("LEASE_END NOT_FOUND rows = %d, want 1", n)
	}
	// The audit of one lease alone.
	only, err := r.svc.ListAudit(r.ctx, &lab, &running, 0)
	if err != nil || len(only) != 3 {
		t.Fatalf("lease audit = %d, %v", len(only), err)
	}
	if many, _ := r.svc.ListAudit(r.ctx, &lab, nil, 5000); len(many) != 3 {
		t.Fatalf("audit over the cap = %d", len(many))
	}
}

// aRefreshPushesAnEstateCarryingTheNewGeneration (TargetLeaseResolversTest).
func TestLeaseARefreshPushesAnEstateCarryingTheNewGeneration(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	running := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")
	queued := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, nil, "QUEUED")
	op := targets.Operator{Actor: "an-operator", Roles: "qits:admin"}

	_, err := r.svc.RefreshLeaseByOwner(r.ctx, running, "qits-ci")
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.RefreshLeaseByOwner(r.ctx, "nope", "qits-ci")
	leaseWant(t, err, 404, "")
	_, err = r.svc.RefreshLeaseByOwner(r.ctx, queued, "qits-workspaces")
	leaseWant(t, err, 409, syserr.LeaseNotRunning)

	s.clear()
	v, err := r.svc.RefreshLeaseByOwner(r.ctx, running, "qits-workspaces")
	if err != nil || v.Generation != 1 {
		t.Fatalf("refresh = %d, %v", v.Generation, err)
	}
	if v, err = r.svc.RefreshLeaseByOperator(r.ctx, running, op); err != nil || v.Generation != 2 {
		t.Fatalf("operator refresh = %d, %v", v.Generation, err)
	}
	found := false
	for _, l := range s.last(protocol.TypeEstate)["leases"].([]map[string]any) {
		if l["leaseId"] == running && l["generation"] == int64(2) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the estate does not carry generation 2: %v", s.last(protocol.TypeEstate))
	}
	_, err = r.svc.RefreshLeaseByOperator(r.ctx, queued, op)
	leaseWant(t, err, 409, syserr.LeaseNotRunning)
	_, err = r.svc.RefreshLeaseByOperator(r.ctx, "00000000-0000-4000-8000-000000000999", op)
	leaseWant(t, err, 404, "")
	var outcomes []string
	for _, a := range r.audit(&lab) {
		if a.Operation == "LEASE_REFRESH" {
			outcomes = append(outcomes, a.Outcome)
		}
	}
	if !slices.Equal(outcomes, []string{"REFRESHED"}) {
		t.Fatalf("LEASE_REFRESH outcomes on lab = %v", outcomes)
	}
	if r.auditOutcomes("LEASE_REFRESH", syserr.LeaseNotRunning) != 1 || r.auditOutcomes("LEASE_REFRESH", "NOT_FOUND") != 1 {
		t.Fatal("a refused refresh was not audited with its code")
	}
}

// NamedVolumeTargetTest: a hold that names a target, and the refusals of one that cannot take it.
func TestLeaseAHoldThatNamesATargetPutsTheVolumeThereOrIsRefused(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	lab2 := r.target("lab-2", 8000)
	quarantined := r.target("sick", 8000)
	none := r.target("none", 0)
	offline := r.target("offline", 8000)
	for _, id := range []string{lab, lab2, quarantined, none} {
		r.connect(id)
	}
	r.exec("update target set quarantined_at=now(), quarantine_reason='sick' where id=$1", quarantined)

	_, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "-bad", nil, false, nil)
	leaseWant(t, err, 400, "")
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rr-1", nil, false, nil)
	leaseWant(t, err, 400, syserr.NotAReleaseWorkKey)
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", nil, false, []string{"gpu"})
	leaseWant(t, err, 400, syserr.UnknownCapability)
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", leasePtr("00000000-0000-4000-8000-000000000999"), false, nil)
	leaseWant(t, err, 404, "")
	for _, id := range []string{quarantined, none, offline} {
		_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", &id, false, nil)
		leaseWant(t, err, 409, syserr.ReleaseTargetUnavailable)
	}
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", &lab, false, []string{"kvm"})
	leaseWant(t, err, 409, syserr.CapabilityUnsupported)

	v, created, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", &lab2, false, nil)
	if err != nil || !created || allocDeref(v.TargetName) != "lab-2" {
		t.Fatalf("hold on lab-2 = %+v %v, %v", v, created, err)
	}
	// anExistingVolumeIsAnsweredWhereItIs
	again, created, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", nil, false, nil)
	if err != nil || created || allocDeref(again.TargetName) != "lab-2" {
		t.Fatalf("hold again = %+v %v, %v", again, created, err)
	}
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", &lab, false, nil)
	leaseWant(t, err, 409, syserr.WorkVolumeTargetMismatch)

	vols, err := r.svc.ListWorkVolumes(r.ctx, leasePtr(leaseRelease), nil)
	if err != nil || len(vols) != 1 || vols[0].VolumeName != v.VolumeName {
		t.Fatalf("volumes = %+v, %v", vols, err)
	}
	if vols, _ := r.svc.ListWorkVolumes(r.ctx, nil, &lab); len(vols) != 0 {
		t.Fatalf("volumes on lab = %+v", vols)
	}

	// Purges: another owner's, a volume in use, an unknown one.
	_, _, err = r.svc.PurgeWorkVolume(r.ctx, leaseRelease, "rel-rr-none", false)
	leaseWant(t, err, 404, "")
	wk := "rel-rr-1"
	step := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab2, "RUNNING")
	_, _, err = r.svc.PurgeWorkVolume(r.ctx, leaseRelease, wk, false)
	leaseWant(t, err, 409, syserr.WorkVolumeInUse)
	r.exec("update lease set state='ENDED', ended_at=now() where id=$1", step)
	purged, deleted, err := r.svc.PurgeWorkVolume(r.ctx, leaseRelease, wk, true)
	if err != nil || deleted || purged.PurgeRequestedAt == nil {
		t.Fatalf("purge = %+v %v, %v", purged, deleted, err)
	}
}

// aVolumeIsHeldOnlyWhereReleaseMemoryIsOffered (ReleaseLeasesTest): with no release target the
// hold is refused unavailable; with one that is only full it is told to wait.
func TestLeaseAVolumeIsHeldOnlyWhereReleaseMemoryIsOffered(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	r.connect(r.target("plain", 0))
	_, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", nil, false, nil)
	leaseWant(t, err, 409, syserr.ReleaseTargetUnavailable)
	_, _, err = r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-1", nil, false, []string{"kvm"})
	leaseWant(t, err, 409, "")
}

// onePreparerStandsOnEachTargetThatOffersReleaseMemory / thePreparerIsItsOwners (ReleaseExecTest).
func TestLeaseOnePreparerStandsOnEachTargetThatOffersReleaseMemory(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	r.target("lab", 8000)
	lab2 := r.target("lab-2", 8000)
	r.target("plain", 0)

	if v, err := r.svc.GetReleasePreparer(r.ctx); err != nil || v.OwnerApp != nil || len(v.Leases) != 0 {
		t.Fatalf("no preparer = %+v, %v", v, err)
	}
	if err := r.svc.DeleteReleasePreparer(r.ctx, leaseRelease, false); err != nil {
		t.Fatalf("delete of none: %v", err)
	}
	_, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, map[string]any{})
	leaseWant(t, err, 400, "")

	spec := leaseSpec()
	spec["env"] = map[string]any{"QITS_TOKEN": "s3cr3t"}
	v, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, spec)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	if v.OwnerApp == nil || *v.OwnerApp != leaseRelease || len(v.Leases) != 2 || v.SpecHash == nil {
		t.Fatalf("preparer = %+v", v)
	}
	pins := []string{}
	for _, l := range v.Leases {
		if l.Role == nil || l.Role.String() != apigen.LeaseRolePreparer.String() || *l.ReleaseMemory != 0 || !strings.HasPrefix(l.OwnerRef, targets.PreparerOwnerRefPrefix) {
			t.Fatalf("preparer lease = %+v", l)
		}
		pins = append(pins, allocDeref(l.PinTargetName))
	}
	slices.Sort(pins)
	if want := []string{"lab", "lab-2"}; !slices.Equal(pins, want) {
		t.Fatalf("preparers pinned to %v, want %v", pins, want)
	}

	_, err = r.svc.PutReleasePreparer(r.ctx, "qits-ci", spec)
	leaseWant(t, err, 403, syserr.PreparerNotOwned)
	leaseWant(t, r.svc.DeleteReleasePreparer(r.ctx, "qits-ci", false), 403, syserr.PreparerNotOwned)

	// A new spec rolls every preparer lease; a target that stops offering loses its preparer.
	spec2 := leaseSpec()
	spec2["env"] = map[string]any{"STEP": "2"}
	v2, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, spec2)
	if err != nil {
		t.Fatalf("put again: %v", err)
	}
	for _, l := range v2.Leases {
		if *l.SpecHash != *v2.SpecHash {
			t.Fatalf("preparer lease %s keeps an old spec", l.ID)
		}
	}
	r.exec("update target set max_release_memory=null where id=$1", lab2)
	r.svc.ReconcileReleasePreparers(r.ctx)
	v3, _ := r.svc.GetReleasePreparer(r.ctx)
	if len(v3.Leases) != 1 || allocDeref(v3.Leases[0].PinTargetName) != "lab" {
		t.Fatalf("live preparers after lab-2 stopped offering = %+v, want lab's alone", v3.Leases)
	}

	// Its target deleted, a preparer ends too (qits-4725), and no other does.
	r.exec("update lease set pin_target_id='00000000-0000-0000-0000-00000000dead' where id=$1", v3.Leases[0].ID)
	r.svc.ReconcileReleasePreparers(r.ctx)
	v5, _ := r.svc.GetReleasePreparer(r.ctx)
	if len(v5.Leases) != 1 || v5.Leases[0].ID == v3.Leases[0].ID || allocDeref(v5.Leases[0].PinTargetName) != "lab" {
		t.Fatalf("preparers after a target was deleted = %+v, want a new one for lab alone", v5.Leases)
	}

	// Removed by an operator: every preparer lease ends.
	if err := r.svc.DeleteReleasePreparer(r.ctx, "qits-ci", true); err != nil {
		t.Fatalf("delete: %v", err)
	}
	v4, _ := r.svc.GetReleasePreparer(r.ctx)
	if v4.OwnerApp != nil || len(v4.Leases) != 0 {
		t.Fatalf("the preparer is still there: %+v", v4)
	}
}

// qits-5082: the preparer's leases are answered through leaseViews, so a lease on a named target
// carries that target's name rather than a bare id.
func TestLeaseThePreparersLeasesNameTheirTarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	if _, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, leaseSpec()); err != nil {
		t.Fatalf("put: %v", err)
	}
	v, err := r.svc.GetReleasePreparer(r.ctx)
	if err != nil || len(v.Leases) != 1 {
		t.Fatalf("preparer = %+v, %v", v, err)
	}
	// The rig runs no allocation pass in the foreground; place the lease as the allocator would.
	r.exec("update lease set target_id=$1 where id=$2", lab, v.Leases[0].ID)
	if v, err = r.svc.GetReleasePreparer(r.ctx); err != nil || len(v.Leases) != 1 {
		t.Fatalf("preparer = %+v, %v", v, err)
	}
	l := v.Leases[0]
	if pin := r.leaseRow(l.ID).PinTargetID; pin == nil || *pin != lab {
		t.Fatalf("preparer pinned to %v, want %s", pin, lab)
	}
	if l.PinTargetName == nil || *l.PinTargetName != "lab" {
		t.Fatalf("PinTargetName = %v, want lab", l.PinTargetName)
	}
	if l.TargetName == nil || *l.TargetName != "lab" {
		t.Fatalf("TargetName = %v, want lab", l.TargetName)
	}
}

// qits-4963: a lease keeps its project's id, and the slug is only shown beside it. Without the slug
// the lease is created, placed, told to its runner, listed and ended all the same.
func TestLeaseAProjectWithoutASlugStopsNoLease(t *testing.T) {
	const project = "11111111-1111-4111-8111-111111111111"
	for name, c := range map[string]struct {
		status int
		slug   *string
	}{
		"known":   {http.StatusOK, leasePtr("qits")},
		"gone":    {http.StatusNotFound, nil},
		"refused": {http.StatusForbidden, nil},
		"down":    {http.StatusServiceUnavailable, nil},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/projects/api/projects/"+project {
					t.Errorf("asked for %s", r.URL.Path)
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(`{"project":{"slug":"qits"}}`))
			}))
			defer srv.Close()
			r := leaseNewRig(t, func(cfg *config.Config) { cfg.Targets.ProjectsURL = srv.URL + "/projects" }, nil)
			lab := r.target("lab", 8000)
			s := r.connect(lab)
			if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-9", nil, false, nil); err != nil {
				t.Fatalf("hold: %v", err)
			}
			in := leaseReleaseIn("rel-rr-9-checkout", "rel-rr-9", 0)
			in.ProjectID = leasePtr(project)
			in.Repository = &targets.RepositoryInput{ProjectID: project, Name: "qits-ci-service"}
			v, err := r.svc.CreateLease(r.ctx, leaseRelease, in)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if _, err := r.svc.Pass(r.ctx); err != nil {
				t.Fatalf("pass: %v", err)
			}
			leaseEventually(t, "an estate naming the project by its id", func() bool {
				for _, f := range s.typed(protocol.TypeEstate) {
					for _, l := range f["leases"].([]map[string]any) {
						if l["leaseId"] == v.ID {
							repo, _ := l["repository"].(map[string]any)
							return repo["projectId"] == project
						}
					}
				}
				return false
			})
			rows, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{})
			if err != nil || len(rows) != 1 || rows[0].State != "GRANTED" || *r.leaseRow(v.ID).ProjectID != project || !reflect.DeepEqual(rows[0].ProjectSlug, c.slug) {
				t.Fatalf("listed = %+v, %v", rows, err)
			}
			if _, err := r.svc.EndLeaseByOwner(r.ctx, v.ID, leaseRelease, "done"); err != nil {
				t.Fatalf("end: %v", err)
			}
			r.svc.OnInventory(r.ctx, lab, protocol.Inventory{}) // its container is gone
			evs := r.outbox.named("TargetLeaseChanged")
			if len(evs) != 1 {
				t.Fatalf("lease events = %+v, want its end", evs)
			}
			if got, _ := evs[0].payload["projectId"].(string); got != strOr(c.slug) {
				t.Fatalf("the event names %q", got)
			}
			if vols, err := r.svc.ListWorkVolumes(r.ctx, nil, nil); err != nil || len(vols) != 1 || vols[0].PurgeRequestedAt != nil || vols[0].LostAt != nil {
				t.Fatalf("volumes = %+v, %v", vols, err)
			}
		})
	}
}

func strOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
