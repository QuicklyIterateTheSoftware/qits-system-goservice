package targets_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func newWarmService(t *testing.T) (*targets.Service, *store.Queries) {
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
	return svc, q
}

func warmRow(t *testing.T, q *store.Queries, slot string) store.WarmImage {
	t.Helper()
	w, err := q.GetWarmImage(context.Background(), slot)
	if err != nil {
		t.Fatalf("warm image %s: %v", slot, err)
	}
	return w
}

// The cause of qits-4286: the default map named "qits/qits-workspace", which nothing releases.
// qits-4309: desks run qits/workspace (qits-4214), and qits/project-agent is released by nothing
// since qits-projects-daemon retired, so qits/workspace warms both slots and every warm package
// is a released slot image.
func TestWarmImagePackagesNameTheReleasedSlotImages(t *testing.T) {
	cfg := config.FromEnv()
	got := cfg.Targets.WarmImagePackages["qits/workspace"]
	if len(got) != 2 || got[0] != "WORKSPACE" || got[1] != "DESK" {
		t.Errorf("WarmImagePackages[qits/workspace] = %v, want [WORKSPACE DESK]", got)
	}
	for pkg := range cfg.Targets.WarmImagePackages {
		if _, ok := config.ReleasedSlotImages[pkg]; !ok {
			t.Errorf("WarmImagePackages names %q, which no repository releases", pkg)
		}
	}
	for _, stale := range []string{"qits/qits-workspace", "qits/project-agent"} {
		if _, ok := cfg.Targets.WarmImagePackages[stale]; ok {
			t.Errorf("WarmImagePackages still names %s, which nothing releases", stale)
		}
		if _, ok := config.ReleasedSlotImages[stale]; ok {
			t.Errorf("ReleasedSlotImages names %s, which nothing releases", stale)
		}
	}
}

func TestCompareCalver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2026.1220.194722", "2026.1220.194722", 0},
		{"2026.1220.194722", "2026.1220.150637", 1},
		{"2026.920.120127", "2026.1216.171628", -1}, // not zero-padded: text order would say 1
		{"2026.1220.94603", "2026.1220.100000", -1},
		{"2027.101.1", "2026.1231.235959", 1},
		{"2026.1220", "2026.1220.1", -1},
	}
	for _, c := range cases {
		if got := targets.CompareCalver(c.a, c.b); got != c.want {
			t.Errorf("CompareCalver(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestOnSoftwareReleaseWarmsTheSlotAndKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)

	// qits/project-agent is retired (qits-4309): its release warms nothing.
	if err := svc.OnSoftwareRelease(ctx, "qits/project-agent", "2026.1220.154118", nil); err != nil {
		t.Fatal(err)
	}
	if rows, err := q.ListWarmImages(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("a qits/project-agent release warmed %d rows (err %v), want 0", len(rows), err)
	}

	if err := svc.OnSoftwareRelease(ctx, "qits/workspace", "2026.1220.194722", nil); err != nil {
		t.Fatal(err)
	}
	// An older release arriving late (both qits-workspace-daemon and qits-workspace-godaemon
	// release qits/workspace) never puts an older image back.
	if err := svc.OnSoftwareRelease(ctx, "qits/workspace", "2026.1220.154732", nil); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		if got := warmRow(t, q, slot).Image; got != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" {
			t.Fatalf("%s image = %q, want the newest qits/workspace", slot, got)
		}
	}

	if err := svc.OnSoftwareRelease(ctx, "qits/qits-network-access-goservice", "2026.1220.223059", nil); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListWarmImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("warm images = %d rows, want 2 (an unrelated image warms nothing)", len(rows))
	}
}

func TestQueuedWarmReleasesMoveOnlyTheNewestPerSlot(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	// The stale rows of the incident: the table as it stood on 2026-12-20.
	if _, err := q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: "2026.1216.171628",
		Image: "registry.qits.wohlben.eu/qits/workspace:2026.1216.171628", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	replay := []struct{ pkg, ver string }{
		{"qits/workspace", "2026.1101.100000"}, // older than the row: must not regress it
		{"qits/workspace", "2026.1220.131136"},
		{"qits/project-agent", "2026.1220.125204"},
		{"qits/workspace", "2026.1220.194722"},
		{"qits/project-agent", "2026.1220.154118"},
		{"qits/workspace", "2026.1220.154732"}, // out of order, older than one already queued
		{"qits/workspace-base", "2026.1220.194133"},
	}
	for _, r := range replay {
		if _, err := svc.QueueWarmRelease(ctx, r.pkg, r.ver, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := warmRow(t, q, "WORKSPACE").Version; got != "2026.1216.171628" {
		t.Fatalf("queueing touched warm_image: WORKSPACE version = %q", got)
	}

	moved, err := svc.FlushWarmReleases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if moved != 2 {
		t.Fatalf("moved = %d, want 2", moved)
	}
	// Both slots take the newest qits/workspace; the replayed qits/project-agent releases warm nothing.
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		if got := warmRow(t, q, slot).Image; got != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" {
			t.Fatalf("%s image = %q", slot, got)
		}
	}
	pending, err := q.ListWarmImagePendingReleases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending after flush = %d rows, want 0", len(pending))
	}
	if moved, err := svc.FlushWarmReleases(ctx); err != nil || moved != 0 {
		t.Fatalf("second flush moved %d (err %v), want 0", moved, err)
	}

	// A queued release older than what a live release already warmed is dropped, not applied.
	if _, err := svc.QueueWarmRelease(ctx, "qits/workspace", "2026.1220.150637", nil); err != nil {
		t.Fatal(err)
	}
	if moved, err := svc.FlushWarmReleases(ctx); err != nil || moved != 0 {
		t.Fatalf("stale queued release moved %d (err %v), want 0", moved, err)
	}
	if got := warmRow(t, q, "WORKSPACE").Version; got != "2026.1220.194722" {
		t.Fatalf("WORKSPACE version = %q after a stale queued release", got)
	}
}
