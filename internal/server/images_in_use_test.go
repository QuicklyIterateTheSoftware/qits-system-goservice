package server_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

const imagesInUsePath = "/system/api/pins/images-in-use"

// inUseReport is what a runner answers to the dry run: the images of the ad-hoc agent and of the
// network-access companion (qits-5448), whose containers no runner started.
const inUseReport = `{"scope":"OWN","targetId":"t","dryRun":true,"examined":9,"bytesReclaimed":0,
 "removed":[{"id":"sha256:01","tags":[],"sizeBytes":1,"reason":"DANGLING"}],
 "kept":[
  {"id":"sha256:02","tags":["registry.qits.wohlben.eu/qits/workspace:2026.1226.181428"],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:03","tags":["registry.qits.wohlben.eu/qits/qits-network-access-goservice:2026.1222.185546",
    "registry.qits.wohlben.eu/qits/qits-network-access-goservice:latest"],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:04","tags":[],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:05","tags":["moby/buildkit:v0.33.0"],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:06","tags":["registry.qits.wohlben.eu/hub/library/busybox:1.37"],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:07","tags":["registry.qits.wohlben.eu/unnested:1"],"sizeBytes":1,"reason":"IN_USE"},
  {"id":"sha256:08","tags":["registry.qits.wohlben.eu/qits/workspace:2026.1224.1"],"sizeBytes":1,"reason":"OUT_OF_SCOPE"}],
 "failed":[],"stopped":null}`

type inUseAnswer struct {
	Code    string
	Message string
	Digests []struct {
		Image, Digest string
		Targets       []string
	}
	Pins []struct {
		Image, Version string
		Targets        []string
	}
	Targets []struct {
		Name, Reading string
		ReadAt        *time.Time
		Unnamed       int
	}
}

func (s *maintenanceSuite) imagesInUse(want int) inUseAnswer {
	s.t.Helper()
	bearer := "Bearer " + s.env.Idp.MintSub(s.t, "dev-qits-orchestrator", "qits:system")
	status, body := s.rawCall(bearer, "GET", imagesInUsePath, "")
	if status != want {
		s.t.Fatalf("status = %d, want %d; body = %s", status, want, body)
	}
	var a inUseAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		s.t.Fatalf("body %s: %v", body, err)
	}
	return a
}

func (a inUseAnswer) refs() []string {
	out := []string{}
	for _, p := range a.Pins {
		out = append(out, p.Image+":"+p.Version+" "+strings.Join(p.Targets, ","))
	}
	return out
}

func (a inUseAnswer) digests() []string {
	out := []string{}
	for _, p := range a.Digests {
		out = append(out, p.Image+"@"+p.Digest+" "+strings.Join(p.Targets, ","))
	}
	return out
}

func (a inUseAnswer) readings() []string {
	out := []string{}
	for _, t := range a.Targets {
		out = append(out, t.Name+" "+t.Reading)
	}
	return out
}

// goAway closes the runner's connection and waits until the service knows.
func (s *maintenanceSuite) goAway() {
	s.t.Helper()
	s.runner.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.env.Registry.AnyGreeted(s.lab) != nil {
		if time.Now().After(deadline) {
			s.t.Fatal("the runner is still connected")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

var labUses = []string{
	"qits/qits-network-access-goservice:2026.1222.185546 lab",
	"qits/qits-network-access-goservice:latest lab",
	"qits/workspace:2026.1226.181428 lab",
}

func TestImagesInUseOfAConnectedTarget(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", inUseReport) })

	a := s.imagesInUse(200)
	if !slices.Equal(a.refs(), labUses) {
		t.Errorf("pins = %q, want %q", a.refs(), labUses)
	}
	// This runner is from before the digests: it names none, and its image without a tag is only counted.
	if len(a.Digests) != 0 {
		t.Errorf("digests = %q, want none", a.digests())
	}
	if len(a.Targets) != 1 || a.Targets[0].Reading != "NOW" || a.Targets[0].Unnamed != 1 || a.Targets[0].ReadAt == nil {
		t.Errorf("targets = %+v, want lab read now with 1 image without a name", a.Targets)
	}
	frames := g.sent()
	if len(frames) != 1 || frames[0]["op"] != "GC_IMAGES" || gcOf(t, frames[0])["dryRun"] != true {
		t.Errorf("frames = %v, want one dry run of GC_IMAGES", frames)
	}

	// A container that is gone: its image is no longer kept.
	g.install(s, func(req map[string]any) map[string]any {
		return dockerResult(req, "OK", `{"dryRun":true,"kept":[]}`)
	})
	if a = s.imagesInUse(200); len(a.Pins) != 0 {
		t.Errorf("pins = %q after the containers went, want none", a.refs())
	}

	for _, role := range []string{"qits:desk", "qits:target-runner"} {
		if st, _ := s.rawCall("Bearer "+s.env.Idp.MintSub(t, "someone", role), "GET", imagesInUsePath, ""); st != 403 {
			t.Errorf("%s = %d, want 403", role, st)
		}
	}
}

// A lease container started by digest has no tag, and a tag may have moved in the registry since: the
// registry has to keep both by digest. A digest no registry of ours has is not one to keep, and
// neither is an image without a name.
func TestImagesInUseByDigest(t *testing.T) {
	const own = "registry.qits.wohlben.eu/"
	index, manifest := "@sha256:"+strings.Repeat("a", 64), "@sha256:"+strings.Repeat("b", 64)
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		return dockerResult(req, "OK", `{"dryRun":true,"kept":[
		 {"id":"1","tags":[],"digests":["`+own+`qits/build-images/release-tools`+index+`"],"reason":"IN_USE"},
		 {"id":"2","tags":["`+own+`qits/workspace:1"],"digests":["`+own+`qits/workspace`+index+`","`+own+`qits/workspace`+manifest+`","`+own+`qits/workspace`+index+`"],"reason":"IN_USE"},
		 {"id":"3","tags":[],"digests":["quay.io/moby/buildkit`+index+`","`+own+`hub/library/busybox`+index+`"],"reason":"IN_USE"},
		 {"id":"4","tags":["`+own+`qits/odd:1"],"digests":["`+own+`unnested`+index+`","`+own+`qits/odd@sha256:short"],"reason":"IN_USE"},
		 {"id":"5","tags":[],"reason":"IN_USE"},
		 {"id":"6","tags":[],"digests":["`+own+`qits/gone`+index+`"],"reason":"OUT_OF_SCOPE"}]}`)
	})
	want := []string{
		"qits/build-images/release-tools" + index + " lab",
		"qits/workspace" + index + " lab",
		"qits/workspace" + manifest + " lab",
	}
	a := s.imagesInUse(200)
	if !slices.Equal(a.digests(), want) || a.Targets[0].Unnamed != 1 {
		t.Errorf("digests = %q, unnamed = %d; want %q and 1", a.digests(), a.Targets[0].Unnamed, want)
	}
	if !slices.Equal(a.refs(), []string{"qits/odd:1 lab", "qits/workspace:1 lab"}) {
		t.Errorf("pins = %q: a digest is no tag", a.refs())
	}
	if gcOf(t, g.sent()[0])["digests"] != true {
		t.Error("the runner was not asked for the digests")
	}

	s.goAway()
	if a = s.imagesInUse(200); !slices.Equal(a.digests(), want) || !slices.Equal(a.readings(), []string{"lab LAST_KNOWN"}) {
		t.Errorf("digests = %q, targets = %q; want the last known list", a.digests(), a.readings())
	}
}

// The stored list is read when a runner connects, not only at the next interval.
func TestImagesInUseAreReadWhenARunnerConnects(t *testing.T) {
	s := connectedLab(t)
	(&gcRunner{}).install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", inUseReport) })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.env.Targets.RunImagesInUse(ctx, time.Hour) }()
	defer func() { stop(); <-done }()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var stored int
		if err := s.env.Pool.QueryRow(ctx, `select count(*) from target_images_in_use where target_id=$1`, s.lab).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the list was not read after the runner connected")
		}
	}
}

func TestImagesInUseOfATargetThatIsAway(t *testing.T) {
	s := connectedLab(t)
	(&gcRunner{}).install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", inUseReport) })
	s.env.Targets.ImagesInUseTick(context.Background())
	s.goAway()

	// However old the list is.
	s.sql(`update target_images_in_use set read_at = now() - interval '400 days'`)
	s.sql(`update target set last_seen_at = now() - interval '400 days'`)
	a := s.imagesInUse(200)
	if !slices.Equal(a.refs(), labUses) || !slices.Equal(a.readings(), []string{"lab LAST_KNOWN"}) {
		t.Errorf("pins = %q, targets = %q; want the last known list", a.refs(), a.readings())
	}

	// It goes with the target.
	s.sql(`delete from target where id=$1`, s.lab)
	if a = s.imagesInUse(200); len(a.Pins) != 0 || len(a.Targets) != 0 {
		t.Errorf("answer = %+v after the target was deleted, want nothing", a)
	}
}

func TestImagesInUseOfATargetThatNeverSaid(t *testing.T) {
	s := connectedLab(t)
	s.goAway()

	s.sql(`update target set last_seen_at = now() - interval '23 hours'`)
	if a := s.imagesInUse(503); a.Code != "IMAGES_IN_USE_UNREADABLE" || !strings.Contains(a.Message, "lab") {
		t.Errorf("answer = %+v, want IMAGES_IN_USE_UNREADABLE that names lab", a)
	}
	s.sql(`update target set last_seen_at = now() - interval '25 hours'`)
	s.sql(`insert into target (id, name, slots_total, created_at) values ($1, 'never-installed', 0, now())`, ids.New().String())
	if a := s.imagesInUse(200); !slices.Equal(a.readings(), []string{"lab NEVER", "never-installed NEVER"}) || len(a.Pins) != 0 {
		t.Errorf("targets = %q, want both listed as NEVER", a.readings())
	}
}

// A connected target that does not say what it uses leaves no answer, even when an older list of it
// is stored: a container may have been started since.
func TestImagesInUseFailClosed(t *testing.T) {
	s := connectedLab(t, func(c *config.Config) { c.Targets.ImagesInUseTimeout = 200 * time.Millisecond })
	s.sql(`insert into target_images_in_use (target_id, images, unnamed, read_at) values ($1, '{qits/workspace:1}', 0, now())`, s.lab)
	cut := func(req map[string]any) map[string]any {
		r := dockerResult(req, "OK", inUseReport)
		r["truncated"] = true
		return r
	}
	for name, answer := range map[string]func(map[string]any) map[string]any{
		"docker failed":  func(req map[string]any) map[string]any { return dockerResult(req, "FAILED", "") },
		"runner too old": func(req map[string]any) map[string]any { return dockerResult(req, "REFUSED", "") },
		"cut off":        cut,
		"no report":      func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"dryRun":true}`) },
		"not a dry run":  func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"dryRun":false,"kept":[]}`) },
		"no JSON":        func(req map[string]any) map[string]any { return dockerResult(req, "OK", `oops`) },
		"does not answer": func(map[string]any) map[string]any {
			return dockerResult(map[string]any{"requestId": "another"}, "OK", "")
		},
	} {
		s.runner.OnDocker(answer)
		if a := s.imagesInUse(503); a.Code != "IMAGES_IN_USE_UNREADABLE" || !strings.Contains(a.Message, "lab is connected") {
			t.Errorf("%s: answer = %+v, want IMAGES_IN_USE_UNREADABLE that names lab", name, a)
		}
	}
	// The failed looks left the stored list alone.
	s.goAway()
	if a := s.imagesInUse(200); !slices.Equal(a.refs(), []string{"qits/workspace:1 lab"}) {
		t.Errorf("pins = %q, want the stored list", a.refs())
	}
}
