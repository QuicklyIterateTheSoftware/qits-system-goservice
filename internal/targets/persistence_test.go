package targets_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type fakeSender struct {
	id     string
	closed bool
}

func (f *fakeSender) ID() string                  { return f.id }
func (f *fakeSender) Send(_ map[string]any) error { return nil }
func (f *fakeSender) Close(_ int, _ string) error { f.closed = true; return nil }
func (f *fakeSender) IsOpen() bool                { return !f.closed }

// TestTargetDroppedAtPersistsAcrossRestart proves that target.dropped_at is persisted
// in PostgreSQL when a target's last greeted runner disconnects, survives a full
// Registry + Service restart without resetting the absent-deadline or offline-grace
// clocks to the new process start time, and is cleared back to NULL on reconnect.
func TestTargetDroppedAtPersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	pool := testkit.OpenDB(t)
	q := store.New(pool.Pool)

	targetID := ids.New().String()
	now := time.Now().UTC().Truncate(time.Second)
	_, err := q.CreateTarget(ctx, store.CreateTargetParams{
		ID:            targetID,
		Name:          "persist-box",
		Description:   ptrStr("restart test target"),
		SlotsTotal:    4,
		SlotsReported: ptrInt32(4),
		CreatedAt:     now.Add(-2 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	if _, err := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
		ID:           targetID,
		ClientID:     ptrStr("target-runner-client-persist"),
		RegisteredAt: &now,
	}); err != nil {
		t.Fatalf("update target registered: %v", err)
	}
	if _, err := pool.Exec(ctx, "update target set max_release_memory=8000 where id=$1", targetID); err != nil {
		t.Fatalf("set max_release_memory: %v", err)
	}

	// Process #1: connect, greet, then disconnect -> dropped_at written to PostgreSQL.
	droppedStore1 := targets.NewDBDroppedStore(q)
	reg1 := runner.NewRegistry(2*time.Minute, time.Minute, 30*time.Second, droppedStore1, slog.Default())
	s1 := &fakeSender{id: "conn-1"}
	reg1.Register(targetID, "target-runner-client-persist", s1)
	reg1.MarkGreeted(ctx, "conn-1", "2026.1217.110530", nil, "")
	if !reg1.Connected(targetID) {
		t.Fatal("expected target connected after MarkGreeted")
	}
	reg1.Unregister(ctx, "conn-1")

	row, err := q.GetTarget(ctx, targetID)
	if err != nil {
		t.Fatalf("get target after disconnect: %v", err)
	}
	if row.DroppedAt == nil {
		t.Fatal("expected target.dropped_at to be persisted in PostgreSQL on disconnect")
	}

	// Backdate dropped_at to 45 minutes ago (past 30m AbsentDeadline and 3m OfflineGrace),
	// then simulate a brand-new service restart (brand-new Registry with fresh startedAt=now).
	droppedAt := now.Add(-45 * time.Minute)
	if err := q.UpdateTargetDroppedAt(ctx, store.UpdateTargetDroppedAtParams{
		ID:        targetID,
		DroppedAt: &droppedAt,
	}); err != nil {
		t.Fatalf("backdate dropped_at: %v", err)
	}

	droppedStore2 := targets.NewDBDroppedStore(q)
	reg2 := runner.NewRegistry(2*time.Minute, time.Minute, 30*time.Second, droppedStore2, slog.Default())

	absent := reg2.AbsentSince(ctx, targetID)
	if absent == nil || !absent.Equal(droppedAt) {
		t.Fatalf("restarted Registry.AbsentSince = %v, want persisted dropped_at %v (startedAt=%v)",
			absent, droppedAt, reg2.StartedAt())
	}
	if reg2.Present(ctx, targetID, now) {
		t.Fatal("restarted Registry.Present = true, want false past reconnect grace")
	}

	// Insert a GRANTED WORKSPACE lease with a work key + a RUNNING RELEASE lease + held release work
	// volume on targetID,
	// then run EndingDeadlineTick and OfflineTargetsTick on the restarted Service immediately after boot.
	cfg := config.FromEnv()
	cfg.Domain = "wohlben.eu"
	cfg.Targets.AbsentDeadline = 30 * time.Minute
	cfg.Targets.OfflineGrace = 3 * time.Minute
	svc2 := targets.NewService(
		pool.Pool, cfg, reg2,
		runner.NewHealthManager(reg2, 5*time.Second),
		runner.NewDockerManager(reg2, 5*time.Second),
		runner.NewExecManager(reg2, 5*time.Second),
		runner.NewImageBuildManager(reg2, 5*time.Second),
		runner.NewSignInManager(reg2, 5*time.Second),
		runner.NewAddresses(cfg), runner.NewPins(cfg),
		runner.NewInstallScript(runner.NewAddresses(cfg), runner.NewPins(cfg)),
		nil, nil, targets.NewEvents(nil, nil, slog.Default()), nil, slog.Default(),
	)
	defer svc2.Close()

	wsLeaseID := ids.New().String()
	wsWorkKey := "ws-restart-1"
	_, err = q.CreateLease(ctx, store.CreateLeaseParams{
		ID:          wsLeaseID,
		SlotType:    "WORKSPACE",
		OwnerApp:    "qits-workspaces-goservice",
		OwnerRef:    "restart-1",
		WorkKey:     &wsWorkKey,
		State:       "GRANTED",
		TargetID:    &targetID,
		Spec:        []byte(`{"image":"registry.qits.wohlben.eu/qits/workspace:2026.1","limits":{"memory":"4g"}}`),
		SpecHash:    ptrStr("h1"),
		RequestedAt: droppedAt,
	})
	if err != nil {
		t.Fatalf("create WORKSPACE lease: %v", err)
	}
	_, _ = pool.Exec(ctx, "update lease set granted_at=$2 where id=$1", wsLeaseID, droppedAt)

	relLeaseID := ids.New().String()
	relWorkKey := "rel-rr-restart"
	relMB := int32(4000)
	_, err = q.CreateLease(ctx, store.CreateLeaseParams{
		ID:            relLeaseID,
		SlotType:      "RELEASE",
		OwnerApp:      "qits-release",
		OwnerRef:      "rr-restart-build",
		WorkKey:       &relWorkKey,
		State:         "RUNNING",
		TargetID:      &targetID,
		Spec:          []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images/maven:2026.1","limits":{"memory":"4000m"}}`),
		SpecHash:      ptrStr("h2"),
		RequestedAt:   droppedAt,
		ReleaseMemory: &relMB,
	})
	if err != nil {
		t.Fatalf("create RELEASE lease: %v", err)
	}
	_, _ = pool.Exec(ctx, "update lease set granted_at=$2, started_at=$2 where id=$1", relLeaseID, droppedAt)

	_, err = q.CreateWorkVolume(ctx, store.CreateWorkVolumeParams{
		OwnerApp:   "qits-release",
		WorkKey:    relWorkKey,
		TargetID:   targetID,
		VolumeName: "qits-system-runner-work-rel-rr-restart-00000000",
		CreatedAt:  droppedAt,
	})
	if err != nil {
		t.Fatalf("create work volume: %v", err)
	}

	// Run deadline sweeps right after restart: OfflineTargetsTick (3m grace) ends RELEASE
	// leases and records lost_work_volume; EndingDeadlineTick (30m deadline) fails GRANTED leases
	// that keep a work volume.
	svc2.OfflineTargetsTick(ctx, now)
	svc2.EndingDeadlineTick(ctx, now)

	wsRow, err := q.GetLease(ctx, wsLeaseID)
	if err != nil {
		t.Fatalf("get WORKSPACE lease: %v", err)
	}
	if wsRow.State != "FAILED" {
		t.Fatalf("WORKSPACE lease state after restart EndingDeadlineTick = %s, want FAILED", wsRow.State)
	}

	relRow, err := q.GetLease(ctx, relLeaseID)
	if err != nil {
		t.Fatalf("get RELEASE lease: %v", err)
	}
	if relRow.State != "ENDED" {
		t.Fatalf("RELEASE lease state after restart OfflineTargetsTick = %s, want ENDED", relRow.State)
	}

	wv, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{
		OwnerApp: "qits-release",
		WorkKey:  relWorkKey,
	})
	if err != nil {
		t.Fatalf("get work volume: %v", err)
	}
	if wv.LostAt == nil {
		t.Fatalf("expected work_volume.lost_at to be set after OfflineTargetsTick, got %+v", wv)
	}

	// Finally reconnect on the restarted Registry -> dropped_at must be cleared to NULL in PostgreSQL.
	s2 := &fakeSender{id: "conn-2"}
	reg2.Register(targetID, "target-runner-client-persist", s2)
	reg2.MarkGreeted(ctx, "conn-2", "2026.1217.110530", nil, "")

	rowAfterReconnect, err := q.GetTarget(ctx, targetID)
	if err != nil {
		t.Fatalf("get target after reconnect: %v", err)
	}
	if rowAfterReconnect.DroppedAt != nil {
		t.Fatalf("expected target.dropped_at to be NULL after reconnect, got %v", *rowAfterReconnect.DroppedAt)
	}
}

// TestLoginIssueSightingPersistsAcrossRestart proves that LoginIssues persists
// first-sighting timestamps in login_issue_sighting so a service restart does not
// reset the login-issues.confirm window before filing an issue at qits-projects,
// and resolves the issue once the login returns to PRESENT.
func TestLoginIssueSightingPersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	pool := testkit.OpenDB(t)
	q := store.New(pool.Pool)

	var (
		mu       sync.Mutex
		created  []map[string]any
		resolved []string
	)
	projectsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/projects/api/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entries": []map[string]any{
					{"project": map[string]any{"id": "proj-1", "slug": "qits"}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/api/work":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			created = append(created, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "work-1",
				"qualifiedId": "qits-9999",
				"status":      "OPEN",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/api/work/qits-9999/status":
			mu.Lock()
			resolved = append(resolved, r.URL.Path)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "work-1",
				"qualifiedId": "qits-9999",
				"status":      "DONE",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(projectsSrv.Close)

	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	targetID := ids.New().String()
	_, err := q.CreateTarget(ctx, store.CreateTargetParams{
		ID:                targetID,
		Name:              "login-box",
		Description:       ptrStr("login issue restart test"),
		SlotsTotal:        4,
		ReservedWorkspace: 1,
		CreatedAt:         t0.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	if _, err := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
		ID:           targetID,
		ClientID:     ptrStr("target-runner-client-login"),
		RegisteredAt: &t0,
	}); err != nil {
		t.Fatalf("update registered: %v", err)
	}
	if _, err := q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{
		ID:               targetID,
		LoginClaude:      ptrStr("ABSENT"),
		LoginKimi:        ptrStr("UNKNOWN"),
		LoginCheckedAt:   &t0,
		CredentialVolume: ptrStr("qits-system-runner-dot-claude-00000000"),
	}); err != nil {
		t.Fatalf("update login: %v", err)
	}

	tCfg := config.FromEnv().Targets
	tCfg.LoginIssuesEnabled = true
	tCfg.LoginIssuesProjectSlug = "qits"
	tCfg.LoginIssuesConfirm = 10 * time.Minute

	bearer := func(_ context.Context) (string, error) { return "Bearer test", nil }
	pClient := peers.NewProjectsClient(projectsSrv.URL+"/projects/api", bearer, nil, slog.Default())
	connected := func(id string) bool { return id == targetID }

	// Pass 1 (before restart): records first sighting in PostgreSQL, does NOT file yet.
	li1 := targets.NewLoginIssues(q, tCfg, pClient, nil, slog.Default())
	if err := li1.Sweep(ctx, t0, connected, func(string) bool { return false }); err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	sightings, err := q.ListLoginIssueSightings(ctx)
	if err != nil {
		t.Fatalf("list sightings: %v", err)
	}
	if len(sightings) != 1 || sightings[0].Subject != "target:"+targetID || sightings[0].Harness != "claude" {
		t.Fatalf("expected 1 persisted sighting for target:%s/claude, got %+v", targetID, sightings)
	}
	if len(created) != 0 {
		t.Fatalf("expected 0 issues filed before confirm window, got %d", len(created))
	}

	// Simulate service restart: brand-new LoginIssues with zero in-memory state.
	// Advance probe reading past the 10-minute confirm window.
	t1 := t0.Add(11 * time.Minute)
	if _, err := q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{
		ID:               targetID,
		LoginClaude:      ptrStr("ABSENT"),
		LoginKimi:        ptrStr("UNKNOWN"),
		LoginCheckedAt:   &t1,
		CredentialVolume: ptrStr("qits-system-runner-dot-claude-00000000"),
	}); err != nil {
		t.Fatalf("update login t1: %v", err)
	}

	li2 := targets.NewLoginIssues(q, tCfg, pClient, nil, slog.Default())
	if err := li2.Sweep(ctx, t1, connected, func(string) bool { return false }); err != nil {
		t.Fatalf("sweep 2 after restart: %v", err)
	}
	mu.Lock()
	gotCreated := len(created)
	mu.Unlock()
	if gotCreated != 1 {
		t.Fatalf("expected 1 issue filed immediately after restart once confirm window elapsed, got %d", gotCreated)
	}

	issues, err := q.ListOpenLoginIssues(ctx)
	if err != nil {
		t.Fatalf("list login_issue: %v", err)
	}
	if len(issues) != 1 || issues[0].Issue != "qits-9999" {
		t.Fatalf("expected 1 open login_issue qits-9999, got %+v", issues)
	}
	sightingsAfterFile, err := q.ListLoginIssueSightings(ctx)
	if err != nil {
		t.Fatalf("list sightings after file: %v", err)
	}
	if len(sightingsAfterFile) != 0 {
		t.Fatalf("expected sighting cleaned up after filing, got %+v", sightingsAfterFile)
	}

	// Pass 3: login recovers to PRESENT -> resolves open issue at qits-projects.
	t2 := t1.Add(time.Minute)
	if _, err := q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{
		ID:               targetID,
		LoginClaude:      ptrStr("PRESENT"),
		LoginKimi:        ptrStr("UNKNOWN"),
		LoginCheckedAt:   &t2,
		CredentialVolume: ptrStr("qits-system-runner-dot-claude-00000000"),
	}); err != nil {
		t.Fatalf("update login PRESENT: %v", err)
	}
	if err := li2.Sweep(ctx, t2, connected, func(string) bool { return false }); err != nil {
		t.Fatalf("sweep 3 recover: %v", err)
	}
	mu.Lock()
	gotResolved := len(resolved)
	mu.Unlock()
	if gotResolved != 1 {
		t.Fatalf("expected 1 issue resolution call on PRESENT, got %d", gotResolved)
	}
	issuesAfterResolve, err := q.ListOpenLoginIssues(ctx)
	if err != nil {
		t.Fatalf("list login_issue after resolve: %v", err)
	}
	if len(issuesAfterResolve) != 0 {
		t.Fatalf("expected 0 open login_issues after resolve, got %+v", issuesAfterResolve)
	}
}

func ptrInt32(v int32) *int32 { return &v }
func ptrStr(v string) *string { return &v }
