package targets_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	libleases "qits.wohlben.eu/qits-system-golib/leases"
	libprotocol "qits.wohlben.eu/qits-system-golib/protocol"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// unreadableSpecs is every value of a spec the runners' decoder refuses, with the field it names.
var unreadableSpecs = map[string]string{
	`"mountPolicy":"STANDARD"`:                             "spec.mountPolicy",
	`"mountPolicy":"ISOLATED"`:                             "spec.mountPolicy",
	`"mountPolicy":""`:                                     "spec.mountPolicy",
	`"mountPolicy":7`:                                      "spec.mountPolicy",
	`"limits":{"pidsLimit":"many"}`:                        "pidsLimit",
	`"limits":{"oomScoreAdj":true}`:                        "oomScoreAdj",
	`"env":"A=b"`:                                          "env",
	`"env":["A=b"]`:                                        "env",
	`"env":{"A":"b"},"limits":{"cpus":"2","pidsLimit":[]}`: "pidsLimit",
}

// unreadableBuilds is the same of an image build.
var unreadableBuilds = map[string]string{
	`"worktree":"/fold"`:                            "imageBuild.worktree",
	`"context":"/workspace"`:                        "imageBuild.context",
	`"context":"a/../../b"`:                         "imageBuild.context",
	`"dockerfileDir":"a b"`:                         "imageBuild.dockerfileDir",
	`"outputDir":"/out"`:                            "imageBuild.outputDir",
	`"dockerfile":"docker/Dockerfile"`:              "imageBuild.dockerfile",
	`"target":"a/b"`:                                "imageBuild.target",
	`"image":"r/x y:1"`:                             "imageBuild.image",
	`"cacheFrom":"r/x;y"`:                           "imageBuild.cacheFrom",
	`"push":true`:                                   "imageBuild.image",
	`"push":true,"image":"r/x:1","outputDir":"out"`: "outputDir",
	`"image":"r/x:1","tags":["r/x:2"]`:              "imageBuild.tags",
	`"push":true,"image":"r/x:1","tags":["r/x 2"]`:  "imageBuild.tags",
	`"push":true,"image":"r/x:1","tags":[" "]`:      "imageBuild.tags",
	`"push":true,"image":"r/x:1","tags":"r/x:2"`:    "tags",
	`"buildArgs":"A=b"`:                             "buildArgs",
	`"buildArgs":{"A-B":"c"}`:                       "A-B",
	`"buildArgs":{"A":"b\nc"}`:                      "buildArg value for A",
}

func jsonMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return m
}

func wantUnreadable(t *testing.T, what string, err error, field string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != 400 || !strings.Contains(se.Message, "No runner can read this lease: ") || !strings.Contains(se.Message, field) {
		t.Errorf("%s: %v, want a 400 that names %s", what, err, field)
	}
}

// qits-4809: a spec no runner can read is refused at every door a spec comes in by, and not stored.
func TestASpecNoRunnerCanReadIsRefusedAtEveryDoor(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	desk, err := r.svc.CreateLease(r.ctx, leaseRelease, targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "desk", Spec: projSpec(projID)})
	if err != nil {
		t.Fatal(err)
	}
	for more, field := range unreadableSpecs {
		spec := func() map[string]any { return jsonMap(t, `{"image":"`+leaseImage+`",`+more+`}`) }
		agents := func() map[string]any {
			s := spec()
			s[targets.SpecProject] = projID
			return s
		}
		_, err := r.svc.CreateLease(r.ctx, leaseRelease, targets.CreateLeaseInput{SlotType: "WORKSPACE", OwnerRef: "x", Spec: agents()})
		wantUnreadable(t, "create "+more, err, field)
		_, err = r.svc.ReplaceLeaseSpec(r.ctx, desk.ID, leaseRelease, agents())
		wantUnreadable(t, "replace "+more, err, field)
		_, err = r.svc.PutReleasePreparer(r.ctx, leaseRelease, spec())
		wantUnreadable(t, "preparer "+more, err, field)
	}
	// Only the preparer's spec keeps a requires member of its own.
	_, err = r.svc.PutReleasePreparer(r.ctx, leaseRelease, jsonMap(t, `{"image":"`+leaseImage+`","requires":"kvm"}`))
	wantUnreadable(t, "preparer requires", err, "requires")

	wk := "rel-b"
	for more, field := range unreadableBuilds {
		_, err := r.svc.CreateLease(r.ctx, leaseRelease, targets.CreateLeaseInput{SlotType: "IMAGE_BUILD", OwnerRef: "b", WorkKey: &wk,
			Spec: leaseSpec(), ImageBuild: jsonMap(t, "{"+more+"}")})
		wantUnreadable(t, "image build "+more, err, field)
	}
	if ls, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{}); err != nil || len(ls) != 1 {
		t.Fatalf("%d leases, %v; want the desk alone", len(ls), err)
	}
}

// What the leases' owners send today, with the client they use, is taken: qits-release's request
// lease and image builds with every field, and a desk's or workspace's limits.
func TestTheSpecsOfTodayAreTaken(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	pids, oom, wk := int64(4096), 500, "rel-1"
	full := libleases.LeaseSpec{Image: leaseImage, User: "1000:1000", Env: map[string]string{"A": "line\nline"},
		Limits: &libleases.Limits{Memory: "4g", MemorySwap: "4g", PidsLimit: &pids, CPUs: "2", OOMScoreAdj: &oom}}
	workspace := full
	workspace.Project = projID
	isolated := full
	isolated.MountPolicy = libleases.MountPolicyGitReadOnly
	for name, c := range map[string]struct {
		slot  string
		spec  libleases.LeaseSpec
		build *libleases.ImageBuild
	}{
		"workspace": {"WORKSPACE", workspace, nil},
		"request":   {"RELEASE", isolated, nil},
		"push": {"IMAGE_BUILD", full, &libleases.ImageBuild{Worktree: "rel/2026.1", Context: ".", DockerfileDir: "docker", Dockerfile: "Dockerfile",
			Target: "app", Image: "registry.qits.example.eu/qits/x:1", Push: true, Tags: []string{"registry.qits.example.eu/qits/x:latest"},
			BuildArgs: map[string]string{"QITS_DOMAIN": "example.eu"}, CacheFrom: "registry.qits.example.eu/qits/x:latest", CacheInline: true}},
		"export": {"IMAGE_BUILD", full, &libleases.ImageBuild{Worktree: "fold", Context: ".", Dockerfile: "release-tools.Dockerfile", Target: "sbom", OutputDir: ".qits-sourcemaps"}},
	} {
		in := targets.CreateLeaseInput{SlotType: c.slot, OwnerRef: name}
		if c.slot != "WORKSPACE" {
			in.WorkKey, in.ReleaseMemory = &wk, leasePtr(0)
		}
		raw, _ := json.Marshal(c.spec)
		in.Spec = jsonMap(t, string(raw))
		if c.build != nil {
			raw, _ = json.Marshal(c.build)
			in.ImageBuild = jsonMap(t, string(raw))
		}
		if _, err := r.svc.CreateLease(r.ctx, leaseRelease, in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A lease stored before the doors refused it stops blocking a runner that refuses the whole estate
// as soon as it ends or fails: its end is sent without what cannot be read.
func TestAStoredUnreadableLeaseIsReadableOnceItIsOver(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	bad := r.lease("WORKSPACE", leaseRelease, "bad", nil, &lab, "FAILED")
	build := r.lease("IMAGE_BUILD", leaseRelease, "build", leasePtr("rel-1"), &lab, "ENDING")
	good := r.lease("WORKSPACE", leaseRelease, "good", nil, &lab, "ENDING")
	r.exec(`update lease set spec=$2 where id=$1`, bad, `{"image":"`+leaseImage+`","mountPolicy":"STANDARD"}`)
	r.exec(`update lease set image_build=$2 where id=$1`, build, `{"context":"/x"}`)
	frame, err := r.svc.EstateOf(r.ctx, lab)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(frame)
	read, err := libprotocol.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]libprotocol.LeaseEntry{}
	for _, l := range read.(libprotocol.Estate).Leases {
		seen[l.LeaseID] = l
	}
	if len(seen) != 3 || seen[bad].Spec != nil || seen[bad].Desired != libprotocol.DesiredEnded || seen[build].ImageBuild != nil {
		t.Fatalf("%+v", seen)
	}
	if seen[good].Spec == nil {
		t.Fatal("a readable lease keeps its spec: the runner redacts its secrets with it")
	}
}
