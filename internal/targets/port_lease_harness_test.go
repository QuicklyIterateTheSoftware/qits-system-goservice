package targets_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// The lease rig is the in-process counterpart of the retired Java FakeTargetRunner + TargetRows:
// a migrated database, a fake qits-idp (commissioning) and qits-onboarding, the runner managers,
// and runners that are in-process senders recording every frame and answering exec calls as told.

const (
	leasePin     = "2026.1217.110530"
	leaseRelease = "qits-release"
	leaseImage   = "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"
)

func leasePtr[T any](v T) *T { return &v }

type leaseEvent struct {
	name    string
	payload map[string]any
}

type leaseOutbox struct {
	mu     sync.Mutex
	events []leaseEvent
	// onNext runs once, inside the next publish.
	onNext func()
}

func (o *leaseOutbox) Publish(_ context.Context, name string, payload any) error {
	raw, _ := json.Marshal(payload)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	o.mu.Lock()
	o.events = append(o.events, leaseEvent{name: name, payload: m})
	fn := o.onNext
	o.onNext = nil
	o.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (o *leaseOutbox) next(fn func()) {
	o.mu.Lock()
	o.onNext = fn
	o.mu.Unlock()
}

func (o *leaseOutbox) named(name string) []leaseEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []leaseEvent
	for _, e := range o.events {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

func (o *leaseOutbox) reset() {
	o.mu.Lock()
	o.events = nil
	o.mu.Unlock()
}

// leaseSender is one runner connection: it records every frame and answers exec and image-build
// frames with what onExec and onBuild return (nil: no answer, so the call times out).
type leaseSender struct {
	id      string
	execs   *runner.ExecManager
	builds  *runner.ImageBuildManager
	mu      sync.Mutex
	frames  []map[string]any
	closed  bool
	onExec  func(frame map[string]any) *protocol.ExecResult
	onBuild func(frame map[string]any) *protocol.ImageBuildResult
}

func (s *leaseSender) ID() string { return s.id }

func (s *leaseSender) Send(frame map[string]any) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("closed")
	}
	s.frames = append(s.frames, frame)
	answer, build := s.onExec, s.onBuild
	s.mu.Unlock()
	if frame["type"] == protocol.TypeExec && answer != nil {
		if res := answer(frame); res != nil {
			res.RequestID, _ = frame["requestId"].(string)
			s.execs.Complete(*res)
		}
	}
	if frame["type"] == protocol.TypeImageBuild && build != nil {
		if res := build(frame); res != nil {
			res.RequestID, _ = frame["requestId"].(string)
			s.builds.Complete(*res)
		}
	}
	return nil
}

func (s *leaseSender) Close(_ int, _ string) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *leaseSender) IsOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

func (s *leaseSender) answer(fn func(frame map[string]any) *protocol.ExecResult) {
	s.mu.Lock()
	s.onExec = fn
	s.mu.Unlock()
}

func (s *leaseSender) answerBuilds(fn func(frame map[string]any) *protocol.ImageBuildResult) {
	s.mu.Lock()
	s.onBuild = fn
	s.mu.Unlock()
}

// typed answers the frames of type typ sent so far.
func (s *leaseSender) typed(typ string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, f := range s.frames {
		if f["type"] == typ {
			out = append(out, f)
		}
	}
	return out
}

func (s *leaseSender) last(typ string) map[string]any {
	all := s.typed(typ)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}

func (s *leaseSender) clear() {
	s.mu.Lock()
	s.frames = nil
	s.mu.Unlock()
}

type leaseRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *db.Pool
	q       *store.Queries
	cfg     config.Config
	reg     *runner.Registry
	execs   *runner.ExecManager
	builds  *runner.ImageBuildManager
	svc     *targets.Service
	outbox  *leaseOutbox
	idp     *testkit.Idp
	onb     *testkit.Onboarding
	arts    *testkit.Artifacts
	senders map[string]*leaseSender // target id -> its latest connection
}

// leaseNewRig wires a service; mod adjusts the configuration first, loginIssues (may be nil)
// is handed to the service.
func leaseNewRig(t *testing.T, mod func(*config.Config), loginIssues func(*store.Queries, config.TargetsConfig) *targets.LoginIssues) *leaseRig {
	t.Helper()
	ctx := context.Background()
	pool := testkit.OpenDB(t)
	idp := testkit.NewIdp(t)
	onb := testkit.NewOnboarding(t)
	log := slog.Default()

	cfg := config.FromEnv()
	cfg.AppName = "qits-system"
	cfg.Environment = "dev"
	cfg.Domain = "wohlben.eu"
	cfg.IdpURL = idp.URL
	cfg.IdpClientID = "dev-qits-system"
	cfg.IdpClientSecret = "suite-secret"
	cfg.Targets.RunnerPin = leasePin
	cfg.Targets.RunnerImage = runner.GoImageRepository
	cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
	cfg.Targets.SlotImages = []string{
		"registry.qits.wohlben.eu/qits/workspace",
		"registry.qits.wohlben.eu/qits/build-images",
	}
	cfg.Targets.ExecTimeout = 500 * time.Millisecond
	cfg.Targets.ExecStartTimeout = 500 * time.Millisecond
	cfg.Targets.NodeMemoryReserve = "2g"
	cfg.Targets.ReleaseImageBuildMemory = 4000
	cfg.Targets.OnboardingURL = onb.URL + "/onboarding"
	cfg.Targets.OnboardingPublicBase = "https://public.qits.wohlben.eu/onboarding"
	cfg.Targets.ProjectsURL = "" // asked for nothing, unless mod names one
	if mod != nil {
		mod(&cfg)
	}

	q := store.New(pool.Pool)
	reg := runner.NewRegistry(cfg.Targets.ReconnectGrace, cfg.Targets.HeartbeatStaleAfter, cfg.Targets.DrainGrace, targets.NewDBDroppedStore(q), log)
	execs := runner.NewExecManager(reg, cfg.Targets.ExecTimeout)
	builds := runner.NewImageBuildManager(reg, cfg.Targets.ExecStartTimeout)
	addresses := runner.NewAddresses(cfg)
	pins := runner.NewPins(cfg)
	comm := peers.NewCommissioner(cfg.IdpURL, cfg.IdpClientID, cfg.IdpClientSecret, &http.Client{Timeout: 5 * time.Second}, log)
	outbox := &leaseOutbox{}
	var li *targets.LoginIssues
	if loginIssues != nil {
		li = loginIssues(q, cfg.Targets)
	}
	svc := targets.NewService(
		pool.Pool, cfg, reg,
		runner.NewHealthManager(reg, 2*time.Second),
		runner.NewDockerManager(reg, 2*time.Second),
		execs,
		builds,
		runner.NewSignInManager(reg, 2*time.Second),
		addresses, pins, runner.NewInstallScript(addresses, pins),
		comm, nil, targets.NewEvents(outbox, peers.NewProjectsClient(cfg.Targets.ProjectsURL, nil, nil, log), log), li, log,
	)
	svc.SetOnboarding(peers.NewOnboardingClient(cfg.Targets.OnboardingURL,
		func(context.Context) (string, error) { return "Bearer suite-system-client", nil },
		&http.Client{Timeout: 5 * time.Second}, log))
	arts := testkit.NewArtifacts()
	svc.SetImageTags(arts)
	t.Cleanup(svc.Close)
	return &leaseRig{
		t: t, ctx: ctx, pool: pool, q: q, cfg: cfg, reg: reg, execs: execs, builds: builds, svc: svc,
		outbox: outbox, idp: idp, onb: onb, arts: arts, senders: map[string]*leaseSender{},
	}
}

// target stores a registered target offering releaseMB of release memory (none at 0), with its
// git and artifacts mirrors when it offers some; it is not connected.
func (r *leaseRig) target(name string, releaseMB int) string {
	r.t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	if _, err := r.q.CreateTarget(r.ctx, store.CreateTargetParams{
		ID: id, Name: name, SlotsTotal: 4, SlotsReported: leasePtr(int32(4)), CreatedAt: now.Add(-24 * time.Hour),
	}); err != nil {
		r.t.Fatalf("create target %s: %v", name, err)
	}
	client := "target-runner-client-" + name
	if _, err := r.q.UpdateTargetRegistered(r.ctx, store.UpdateTargetRegisteredParams{ID: id, ClientID: &client, RegisteredAt: &now}); err != nil {
		r.t.Fatalf("register target %s: %v", name, err)
	}
	if releaseMB > 0 {
		r.exec("update target set max_release_memory=$2, git_mirror=true, artifacts_mirror=true where id=$1", id, releaseMB)
	}
	return id
}

// connect greets a new runner connection of targetID through OnHello, at the pin.
func (r *leaseRig) connect(targetID string) *leaseSender {
	r.t.Helper()
	return r.connectWith(targetID, protocol.Hello{
		RunnerVersion: leasePin, CapabilityVersion: protocol.CapabilityVersion, Slots: 4,
		Capabilities: map[string]any{"docker": true, "releaseIsolation": true, "hostname": "node-1"},
	})
}

func (r *leaseRig) connectWith(targetID string, hello protocol.Hello) *leaseSender {
	r.t.Helper()
	t, err := r.q.GetTarget(r.ctx, targetID)
	if err != nil {
		r.t.Fatalf("get target: %v", err)
	}
	s := &leaseSender{id: "conn-" + ids.New().String(), execs: r.execs, builds: r.builds}
	client := ""
	if t.ClientID != nil {
		client = *t.ClientID
	}
	r.reg.Register(targetID, client, s)
	r.svc.OnHello(r.ctx, targetID, s.id, hello)
	r.senders[targetID] = s
	return s
}

// drop disconnects targetID's latest runner connection.
func (r *leaseRig) drop(targetID string) {
	r.t.Helper()
	s := r.senders[targetID]
	_ = s.Close(1000, "bye")
	r.reg.Unregister(r.ctx, s.id)
	r.svc.OnDisconnected(r.ctx, targetID)
}

func (r *leaseRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// lease stores a lease row directly in state on targetID (nil: unplaced).
func (r *leaseRig) lease(slot, owner, ownerRef string, workKey, targetID *string, state string) string {
	r.t.Helper()
	id := ids.New().String()
	asked := time.Now().UTC().Add(-time.Minute)
	var mb *int32
	if slot == "RELEASE" || slot == "IMAGE_BUILD" {
		mb = leasePtr(int32(1000))
	}
	var imageBuild []byte
	if slot == "IMAGE_BUILD" {
		imageBuild = []byte(`{"repository":"qits-ci-service","dockerfile":"Dockerfile"}`)
	}
	if _, err := r.q.CreateLease(r.ctx, store.CreateLeaseParams{
		ID: id, SlotType: slot, OwnerApp: owner, OwnerRef: ownerRef, WorkKey: workKey,
		State: state, TargetID: targetID, ReleaseMemory: mb, RequestedAt: asked, ImageBuild: imageBuild,
		Spec:     []byte(`{"image":"` + leaseImage + `","limits":{"memory":"1000m"}}`),
		SpecHash: leasePtr("h-" + ownerRef),
	}); err != nil {
		r.t.Fatalf("create lease %s: %v", ownerRef, err)
	}
	switch state {
	case "GRANTED":
		r.exec("update lease set granted_at=$2 where id=$1", id, asked)
	case "RUNNING", "EXITED", "FAILED", "ENDING":
		r.exec("update lease set granted_at=$2, started_at=$2 where id=$1", id, asked)
	}
	return id
}

func (r *leaseRig) leaseRow(id string) store.Lease {
	r.t.Helper()
	l, err := r.q.GetLease(r.ctx, id)
	if err != nil {
		r.t.Fatalf("get lease %s: %v", id, err)
	}
	return l
}

func (r *leaseRig) targetRow(id string) store.Target {
	r.t.Helper()
	t, err := r.q.GetTarget(r.ctx, id)
	if err != nil {
		r.t.Fatalf("get target %s: %v", id, err)
	}
	return t
}

// runningExec stores a RUNNING command of leaseID, started (confirmed) or not.
func (r *leaseRig) runningExec(leaseID string, started bool, createdAgo time.Duration) string {
	r.t.Helper()
	id := ids.New().String()
	created := time.Now().UTC().Add(-createdAgo)
	if _, err := r.q.CreateLeaseExec(r.ctx, store.CreateLeaseExecParams{
		ID: id, LeaseID: leaseID, Argv: []byte(`["true"]`), EnvKeys: []byte(`[]`), State: "RUNNING", CreatedAt: created,
	}); err != nil {
		r.t.Fatalf("create exec: %v", err)
	}
	if started {
		r.exec("update lease_exec set started_at=$2 where id=$1", id, created)
	}
	return id
}

func (r *leaseRig) execRow(id string) store.LeaseExec {
	r.t.Helper()
	e, err := r.q.GetLeaseExec(r.ctx, id)
	if err != nil {
		r.t.Fatalf("get exec %s: %v", id, err)
	}
	return e
}

func (r *leaseRig) audit(targetID *string) []targets.TargetAuditView {
	r.t.Helper()
	rows, err := r.svc.ListAudit(r.ctx, targetID, nil, 1000)
	if err != nil {
		r.t.Fatalf("list audit: %v", err)
	}
	return rows
}

// auditOutcomes counts the audit rows of op with outcome, a target's or not.
func (r *leaseRig) auditOutcomes(op, outcome string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, "select count(*) from target_audit where operation=$1 and outcome=$2", op, outcome).Scan(&n); err != nil {
		r.t.Fatalf("count audit: %v", err)
	}
	return n
}

// leaseWant asserts err is a syserr with status (0: any) and code ("" : any).
func leaseWant(t *testing.T, err error, status int, code string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a %d %s", err, status, code)
	}
	if (status != 0 && se.Status != status) || (code != "" && se.Code != code) {
		t.Fatalf("error = %d %s (%s), want %d %s", se.Status, se.Code, se.Message, status, code)
	}
}

// leaseEventually polls cond until it holds or 5s pass.
func leaseEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// releaseSpec is a RELEASE lease's spec as qits-release sends it.
func leaseSpec() map[string]any {
	return map[string]any{"image": leaseImage}
}
