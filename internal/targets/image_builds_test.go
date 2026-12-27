package targets_test

import (
	"reflect"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Image builds in a release lease on its node's shared builder (qits-5338).

const buildImage = "qits/qits-ci-service"

type buildFixture struct {
	r     *leaseRig
	lab   string
	lease string
	s     *leaseSender
}

func runningRelease(t *testing.T) *buildFixture {
	t.Helper()
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	id := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", leasePtr("rel-rr-1"), &lab, "RUNNING")
	return &buildFixture{r: r, lab: lab, lease: id}
}

// buildingRelease is a RUNNING release lease on a connected target with a shared builder.
func buildingRelease(t *testing.T) *buildFixture {
	t.Helper()
	f := runningRelease(t)
	f.s = f.r.connectWith(f.lab, protocol.Hello{
		RunnerVersion: leasePin, CapabilityVersion: protocol.CapabilityVersion, Slots: 4,
		Capabilities: map[string]any{"docker": true, "releaseIsolation": true, "sharedBuilder": true},
	})
	return f
}

func (f *buildFixture) begin(buildID string) (targets.LeaseImageBuildView, error) {
	return f.r.svc.BeginLeaseImageBuild(f.r.ctx, f.lease, buildID, leaseRelease, false, buildImage)
}

func (f *buildFixture) end(buildID string) error {
	return f.r.svc.EndLeaseImageBuild(f.r.ctx, f.lease, buildID, leaseRelease, false)
}

func buildAnswer(status string, address, detail *string) func(map[string]any) *protocol.ImageBuildResult {
	return func(map[string]any) *protocol.ImageBuildResult {
		return &protocol.ImageBuildResult{Status: status, Address: address, Detail: detail}
	}
}

func TestImageBuildBeginsAndEndsOnTheRunner(t *testing.T) {
	f := buildingRelease(t)
	f.s.answerBuilds(buildAnswer("OK", leasePtr("tcp://b:1234"), nil))
	// A repeat asks the runner again, which knows the build.
	for range 2 {
		v, err := f.begin("b1")
		if err != nil || v.Address == nil || *v.Address != "tcp://b:1234" || v.Detail != nil {
			t.Fatalf("begin = %+v, %v", v, err)
		}
	}
	frames := f.s.typed(protocol.TypeImageBuild)
	if len(frames) != 2 {
		t.Fatalf("%d frames, want 2", len(frames))
	}
	for _, fr := range frames {
		delete(fr, "requestId")
	}
	want := map[string]any{"type": "image-build", "op": "BEGIN", "leaseId": f.lease, "buildId": "b1", "image": leasePtr(buildImage)}
	if !reflect.DeepEqual(frames[0], want) || !reflect.DeepEqual(frames[1], want) {
		t.Errorf("frames = %v, want %v twice", frames, want)
	}

	f.s.answerBuilds(buildAnswer("OK", nil, leasePtr("it did not start")))
	if v, err := f.begin("b2"); err != nil || v.Address != nil || *v.Detail != "it did not start" {
		t.Errorf("begin without an address = %+v, %v", v, err)
	}

	if err := f.end("b1"); err != nil {
		t.Fatalf("end: %v", err)
	}
	if fr := f.s.last(protocol.TypeImageBuild); fr["op"] != "END" || fr["buildId"] != "b1" || fr["image"] != (*string)(nil) {
		t.Errorf("end frame = %v", fr)
	}
	// An operator may do both in anybody's lease.
	if _, err := f.r.svc.BeginLeaseImageBuild(f.r.ctx, f.lease, "b3", "", true, buildImage); err != nil {
		t.Errorf("an operator's begin: %v", err)
	}
	if err := f.r.svc.EndLeaseImageBuild(f.r.ctx, f.lease, "b3", "", true); err != nil {
		t.Errorf("an operator's end: %v", err)
	}
}

// What is refused before the runner is asked.
func TestImageBuildRefusalsBeforeTheRunner(t *testing.T) {
	f := buildingRelease(t)
	f.s.answerBuilds(buildAnswer("OK", nil, nil))
	both := func(what, lease, buildID, owner string, status int, code string) {
		t.Helper()
		_, err := f.r.svc.BeginLeaseImageBuild(f.r.ctx, lease, buildID, owner, false, buildImage)
		t.Log(what)
		leaseWant(t, err, status, code)
		leaseWant(t, f.r.svc.EndLeaseImageBuild(f.r.ctx, lease, buildID, owner, false), status, code)
	}
	for _, id := range []string{"", ".", "..", "a b", "a/b", "ü", "b1\n", strings.Repeat("x", 129)} {
		both("build id "+id, f.lease, id, leaseRelease, 400, "")
	}
	both("another owner", f.lease, "b1", "qits-ci", 403, syserr.NotYourLease)
	both("no such lease", "0b5a8e2c-1d3f-4a6b-8c9d-2e4f6a8b0c1d", "b1", leaseRelease, 404, syserr.NoSuchLease)
	both("no lease id", "x", "b1", leaseRelease, 404, syserr.NoSuchLease)
	ws := f.r.lease("WORKSPACE", leaseRelease, "ws", nil, &f.lab, "RUNNING")
	both("a workspace", ws, "b1", leaseRelease, 409, syserr.NotAReleaseLease)
	for _, image := range []string{"", " "} {
		_, err := f.r.svc.BeginLeaseImageBuild(f.r.ctx, f.lease, "b1", leaseRelease, false, image)
		leaseWant(t, err, 400, "")
	}
	for _, state := range []string{"QUEUED", "GRANTED", "EXITED", "FAILED", "ENDING", "ENDED"} {
		id := f.r.lease("RELEASE", leaseRelease, "rel-"+state, nil, &f.lab, state)
		_, err := f.r.svc.BeginLeaseImageBuild(f.r.ctx, id, "b1", leaseRelease, false, buildImage)
		leaseWant(t, err, 409, syserr.LeaseNotRunning)
	}
	if got := f.s.typed(protocol.TypeImageBuild); len(got) != 0 {
		t.Errorf("the runner was asked: %v", got)
	}
}

// An end reaches the runner whatever became of the lease.
func TestImageBuildEndsInALeaseThatIsOver(t *testing.T) {
	f := buildingRelease(t)
	f.s.answerBuilds(buildAnswer("OK", nil, nil))
	for i, state := range []string{"EXITED", "FAILED", "ENDING", "ENDED"} {
		id := f.r.lease("RELEASE", leaseRelease, "rel-"+state, nil, &f.lab, state)
		if err := f.r.svc.EndLeaseImageBuild(f.r.ctx, id, "b1", leaseRelease, false); err != nil {
			t.Errorf("%s: %v", state, err)
		}
		if got := f.s.typed(protocol.TypeImageBuild); len(got) != i+1 || got[i]["leaseId"] != id {
			t.Errorf("%s: frames = %v", state, got)
		}
	}
	// A lease without a target has no runner to ask.
	never := f.r.lease("RELEASE", leaseRelease, "rel-never", nil, nil, "ENDED")
	if err := f.r.svc.EndLeaseImageBuild(f.r.ctx, never, "b1", leaseRelease, false); err != nil {
		t.Errorf("a lease without a target: %v", err)
	}
	// A runner that does not know the lease has nothing to end.
	f.s.answerBuilds(buildAnswer("NOT_FOUND", nil, nil))
	if err := f.end("b1"); err != nil {
		t.Errorf("NOT_FOUND: %v", err)
	}
}

func TestImageBuildRunnerRefusals(t *testing.T) {
	f := buildingRelease(t)
	for _, c := range []struct {
		status, detail string
		code           int
		name, message  string
	}{
		{"REFUSED", "the node's disk is short", 409, syserr.ImageBuildRefused, "the node's disk is short"},
		{"REFUSED", "", 409, syserr.ImageBuildRefused, "the runner refused the image build"},
		{"NOT_FOUND", "no lease here", 409, syserr.LeaseNotRunning, "no lease here"},
		{"FAILED", "docker is gone", 502, syserr.DockerFailed, "docker is gone"},
	} {
		f.s.answerBuilds(buildAnswer(c.status, nil, &c.detail))
		_, err := f.begin("b1")
		leaseWant(t, err, c.code, c.name)
		if !strings.Contains(syserr.MessageOf(err), c.message) {
			t.Errorf("%s: message = %q", c.status, syserr.MessageOf(err))
		}
	}
	f.s.answerBuilds(buildAnswer("FAILED", nil, leasePtr("docker is gone")))
	leaseWant(t, f.end("b1"), 502, syserr.DockerFailed)

	// No answer: the caller asks again.
	f.s.answerBuilds(nil)
	_, err := f.begin("b1")
	leaseWant(t, err, 504, syserr.RunnerTimeout)
	leaseWant(t, f.end("b1"), 504, syserr.RunnerTimeout)

	f.r.drop(f.lab)
	_, err = f.begin("b1")
	leaseWant(t, err, 409, syserr.TargetUnavailable)
	leaseWant(t, f.end("b1"), 409, syserr.TargetUnavailable)
}

// A runner that does not report sharedBuilder would never answer, so it is not asked.
func TestImageBuildNeedsARunnerWithASharedBuilder(t *testing.T) {
	f := runningRelease(t)
	f.s = f.r.connect(f.lab)
	_, err := f.begin("b1")
	leaseWant(t, err, 409, syserr.SharedBuilderUnsupported)
	leaseWant(t, f.end("b1"), 409, syserr.SharedBuilderUnsupported)
	f.r.exec(`update target set capabilities='{"sharedBuilder":false}' where id=$1`, f.lab)
	_, err = f.begin("b1")
	leaseWant(t, err, 409, syserr.SharedBuilderUnsupported)
	if got := f.s.typed(protocol.TypeImageBuild); len(got) != 0 {
		t.Errorf("the runner was asked: %v", got)
	}
}
