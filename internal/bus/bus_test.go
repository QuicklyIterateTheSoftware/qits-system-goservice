package bus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type fixture struct {
	ctx  context.Context
	q    *store.Queries
	deps Deps
	logs *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := testkit.OpenDB(t)
	q := store.New(pool.Pool)
	reg := runner.NewRegistry(2*time.Minute, time.Minute, 30*time.Second, targets.NewDBDroppedStore(q), slog.Default())
	cfg := config.FromEnv()
	cfg.Domain = "wohlben.eu"
	cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
	svc := targets.NewService(
		pool.Pool, cfg, reg,
		runner.NewHealthManager(reg, 5*time.Second),
		runner.NewDockerManager(reg, 5*time.Second),
		runner.NewExecManager(reg, 5*time.Second),
		runner.NewSignInManager(reg, 5*time.Second),
		runner.NewAddresses(cfg), runner.NewPins(cfg),
		runner.NewInstallScript(runner.NewAddresses(cfg), runner.NewPins(cfg)),
		nil, nil, targets.NewEvents(nil, nil, slog.Default()), nil, slog.Default(),
	)
	t.Cleanup(svc.Close)
	logs := &bytes.Buffer{}
	return &fixture{
		ctx:  context.Background(),
		q:    q,
		deps: Deps{Targets: svc, Log: slog.New(slog.NewTextHandler(logs, nil))},
		logs: logs,
	}
}

// release is a SoftwareRelease payload as qits-release-service sends it (taken from the log on
// 2026-12-20): repoId/repository/repoName, no eventId.
func release(pkg, version, repoName string) eventstream.Frame {
	return eventstream.Frame{
		ID:   ids.New().String(),
		Name: "SoftwareRelease",
		Payload: `{"packageName":"` + pkg + `","packageType":"docker","priority":"LOWEST","projectId":"qits",` +
			`"releaseRequestQualifiedId":"qwgd-rr-1","repoId":"80b00991-dcc0-435c-aea7-a1cef77a6c8f",` +
			`"repoName":"` + repoName + `","repository":"80b00991-dcc0-435c-aea7-a1cef77a6c8f",` +
			`"section":"artifacts","version":"` + version + `"}`,
	}
}

func (f *fixture) image(t *testing.T, slot string) string {
	t.Helper()
	w, err := f.q.GetWarmImage(f.ctx, slot)
	if err != nil {
		return ""
	}
	return w.Image
}

func TestTheWarmImagesConsumerReplaysFromTheEpochUnderANewID(t *testing.T) {
	var l eventstream.Listener
	for _, c := range Listeners(Deps{}) {
		if c.ConsumerID == ConsumerWarmImages {
			l = c
		}
	}
	if l.ConsumerID == "" {
		t.Fatal("no warm-images listener")
	}
	if l.ConsumerID == "system.targets.warm-images" {
		t.Fatal("the warm-images consumer still has the id whose watermark stands past releases it never applied")
	}
	if !l.ReplayFromEpoch {
		t.Fatal("the warm-images consumer does not replay from the epoch")
	}
}

func TestALiveSlotImageReleaseWarmsItsSlot(t *testing.T) {
	f := newFixture(t)
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/workspace", "2026.1220.194722", "qits-workspace-godaemon")); err != nil {
		t.Fatal(err)
	}
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/project-agent", "2026.1220.154118", "qits-projects-daemon")); err != nil {
		t.Fatal(err)
	}
	// One qits/workspace release warms both slots (qits-4309); qits/project-agent warms nothing.
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		if got := f.image(t, slot); got != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" {
			t.Fatalf("%s = %q", slot, got)
		}
	}
}

func TestAReplayQueuesUntilCaughtUpThenTheNewestMoves(t *testing.T) {
	f := newFixture(t)
	caughtUp := errors.New("catching up")
	f.deps.CaughtUp = func(context.Context) error { return caughtUp }

	for _, r := range []eventstream.Frame{
		release("qits/workspace", "2026.1220.131136", "qits-workspace-daemon"),
		release("qits/workspace", "2026.1220.194722", "qits-workspace-godaemon"),
		release("qits/project-agent", "2026.1220.154118", "qits-projects-daemon"),
	} {
		if err := handleSoftwareRelease(f.ctx, f.deps, r); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.image(t, "WORKSPACE"); got != "" {
		t.Fatalf("a replayed release reached warm_image before the consumer caught up: %q", got)
	}

	// Caught up: the next live release moves the queue first, then applies itself.
	caughtUp = nil
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/workspace", "2026.1220.150000", "qits-workspace-daemon")); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		if got := f.image(t, slot); got != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" {
			t.Fatalf("%s = %q, want the newest replayed (an older live release never moves it back)", slot, got)
		}
	}
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/workspace", "2026.1220.200000", "qits-workspace-godaemon")); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		if got := f.image(t, slot); got != "registry.qits.wohlben.eu/qits/workspace:2026.1220.200000" {
			t.Fatalf("%s = %q, want the live release", slot, got)
		}
	}
}

func TestAReleaseItCannotMapIsAWarnNotASilentSkip(t *testing.T) {
	f := newFixture(t)

	if err := handleSoftwareRelease(f.ctx, f.deps, eventstream.Frame{ID: ids.New().String(), Payload: `{not json`}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logs.String(), "level=WARN") || !strings.Contains(f.logs.String(), "malformed SoftwareRelease") {
		t.Fatalf("malformed payload logged no WARN: %s", f.logs.String())
	}
	f.logs.Reset()

	if err := handleSoftwareRelease(f.ctx, f.deps, eventstream.Frame{ID: ids.New().String(),
		Payload: `{"packageType":"docker","packageName":"qits/workspace"}`}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logs.String(), "without packageName or version") {
		t.Fatalf("incomplete release logged no WARN: %s", f.logs.String())
	}
	f.logs.Reset()

	// A DESK lease runs qits/desk-next, which no warm package names: its release is a slot image
	// this service cannot warm, the very shape of qits-4286.
	if _, err := f.q.CreateLease(f.ctx, store.CreateLeaseParams{
		ID: ids.New().String(), SlotType: "DESK", OwnerApp: "qits-projects", OwnerRef: "desk-1",
		State: "QUEUED", Spec: []byte(`{"image":"registry.qits.wohlben.eu/qits/desk-next:2026.1220.1"}`),
		RequestedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/desk-next", "2026.1220.2", "qits-desk-next")); err != nil {
		t.Fatal(err)
	}
	out := f.logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "qits/desk-next") || !strings.Contains(out, "slotType=DESK") {
		t.Fatalf("unmapped slot image logged no WARN: %s", out)
	}
	f.logs.Reset()

	// An ordinary image no slot runs stays quiet.
	if err := handleSoftwareRelease(f.ctx, f.deps, release("qits/qits-network-access-goservice", "2026.1220.223059", "qits-network-access-goservice")); err != nil {
		t.Fatal(err)
	}
	if f.logs.Len() != 0 {
		t.Fatalf("an unrelated release logged: %s", f.logs.String())
	}
}
