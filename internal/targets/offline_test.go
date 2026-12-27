package targets_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// A target offline past the grace gives up its release work (qits-3962), ported from the retired
// Java OfflineTargetsTest: its release volumes are lost, their leases ENDED and their commands
// FAILED, a hold of that work is refused WORK_VOLUME_LOST until its owner purges it, the next hold
// lands on an online target, and a returning runner is told to purge what was lost there.

const offlineGrace = 3 * time.Minute

type recordedEvent struct {
	name    string
	payload map[string]any
}

type recordingOutbox struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (o *recordingOutbox) Publish(_ context.Context, name string, payload any) error {
	raw, _ := json.Marshal(payload)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	o.mu.Lock()
	o.events = append(o.events, recordedEvent{name: name, payload: m})
	o.mu.Unlock()
	return nil
}

func (o *recordingOutbox) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.events)
}

// published answers whether name was published with field id and the given state.
func (o *recordingOutbox) published(name, field, id, state string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, e := range o.events {
		if e.name == name && e.payload[field] == id && e.payload["state"] == state {
			return true
		}
	}
	return false
}

type offlineFleet struct {
	t      *testing.T
	ctx    context.Context
	pool   *db.Pool
	q      *store.Queries
	reg    *runner.Registry
	svc    *targets.Service
	outbox *recordingOutbox
	lab    string
	lab2   string
	conns  map[string]string
}

func newOfflineFleet(t *testing.T) *offlineFleet {
	t.Helper()
	ctx := context.Background()
	pool := testkit.OpenDB(t)
	q := store.New(pool.Pool)
	reg := runner.NewRegistry(2*time.Minute, time.Minute, 30*time.Second, targets.NewDBDroppedStore(q), slog.Default())
	cfg := config.FromEnv()
	cfg.Domain = "wohlben.eu"
	cfg.Targets.OfflineGrace = offlineGrace
	cfg.Targets.ReleaseImageBuildMemory = 4000
	outbox := &recordingOutbox{}
	svc := targets.NewService(
		pool.Pool, cfg, reg,
		runner.NewHealthManager(reg, 5*time.Second),
		runner.NewDockerManager(reg, 5*time.Second),
		runner.NewExecManager(reg, 5*time.Second),
		runner.NewImageBuildManager(reg, 5*time.Second),
		runner.NewSignInManager(reg, 5*time.Second),
		runner.NewAddresses(cfg), runner.NewPins(cfg),
		runner.NewInstallScript(runner.NewAddresses(cfg), runner.NewPins(cfg)),
		nil, nil, targets.NewEvents(outbox, nil, slog.Default()), nil, slog.Default(),
	)
	t.Cleanup(svc.Close)
	f := &offlineFleet{t: t, ctx: ctx, pool: pool, q: q, reg: reg, svc: svc, outbox: outbox, conns: map[string]string{}}
	f.lab = f.target("lab", 16000)
	f.lab2 = f.target("lab-2", 16000)
	return f
}

// target declares a connected target offering releaseMB of release memory (none at 0).
func (f *offlineFleet) target(name string, releaseMB int) string {
	f.t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	if _, err := f.q.CreateTarget(f.ctx, store.CreateTargetParams{
		ID: id, Name: name, SlotsTotal: 4, SlotsReported: ptrInt32(4), CreatedAt: now.Add(-24 * time.Hour),
	}); err != nil {
		f.t.Fatalf("create target %s: %v", name, err)
	}
	client := "target-runner-client-" + name
	if _, err := f.q.UpdateTargetRegistered(f.ctx, store.UpdateTargetRegisteredParams{ID: id, ClientID: &client, RegisteredAt: &now}); err != nil {
		f.t.Fatalf("register target %s: %v", name, err)
	}
	if releaseMB > 0 {
		if _, err := f.pool.Exec(f.ctx, "update target set max_release_memory=$2 where id=$1", id, releaseMB); err != nil {
			f.t.Fatalf("set release memory of %s: %v", name, err)
		}
	}
	f.connect(id)
	return id
}

func (f *offlineFleet) connect(targetID string) {
	f.t.Helper()
	t, err := f.q.GetTarget(f.ctx, targetID)
	if err != nil {
		f.t.Fatalf("get target: %v", err)
	}
	conn := "conn-" + ids.New().String()
	f.reg.Register(targetID, *t.ClientID, &fakeSender{id: conn})
	f.reg.MarkGreeted(f.ctx, conn, "2026.1217.110530", nil, "")
	if !f.reg.Connected(targetID) {
		f.t.Fatalf("target %s is not connected", t.Name)
	}
	f.conns[targetID] = conn
}

// drop disconnects targetID's runner and answers since when it is absent.
func (f *offlineFleet) drop(targetID string) time.Time {
	f.t.Helper()
	f.reg.Unregister(f.ctx, f.conns[targetID])
	if f.reg.Connected(targetID) {
		f.t.Fatal("target still connected after its runner went")
	}
	since := f.reg.AbsentSince(f.ctx, targetID)
	if since == nil {
		f.t.Fatal("no absent-since after the runner went")
	}
	return *since
}

func (f *offlineFleet) hold(workKey string, on *string) (targets.WorkVolumeView, error) {
	v, _, err := f.svc.HoldWorkVolume(f.ctx, admitRelease, workKey, on, false, nil)
	return v, err
}

// lease creates a lease row directly; targetID nil leaves it unplaced.
func (f *offlineFleet) lease(slot, owner, ownerRef string, workKey, targetID, role *string, state string) string {
	f.t.Helper()
	id := ids.New().String()
	asked := time.Now().UTC().Add(-time.Minute)
	var mb *int32
	var imageBuild []byte
	if slot == "RELEASE" || slot == "IMAGE_BUILD" {
		v := int32(1000)
		mb = &v
	}
	if slot == "IMAGE_BUILD" {
		imageBuild = []byte(`{"repository":"qits-ci-service","dockerfile":"Dockerfile"}`)
	}
	if _, err := f.q.CreateLease(f.ctx, store.CreateLeaseParams{
		ID: id, SlotType: slot, OwnerApp: owner, OwnerRef: ownerRef, WorkKey: workKey,
		State: state, TargetID: targetID, ReleaseMemory: mb, RequestedAt: asked, Role: role, ImageBuild: imageBuild,
		Spec:     []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images/maven:2026.1","limits":{"memory":"1000m"}}`),
		SpecHash: ptrStr("h-" + ownerRef),
	}); err != nil {
		f.t.Fatalf("create lease %s: %v", ownerRef, err)
	}
	if targetID != nil {
		if _, err := f.pool.Exec(f.ctx, "update lease set granted_at=$2, started_at=$2 where id=$1", id, asked); err != nil {
			f.t.Fatalf("start lease %s: %v", ownerRef, err)
		}
	}
	return id
}

// command puts a RUNNING command of leaseID in the request directory workKey.
func (f *offlineFleet) command(leaseID, workKey string) string {
	f.t.Helper()
	id := ids.New().String()
	if _, err := f.q.CreateLeaseExec(f.ctx, store.CreateLeaseExecParams{
		ID: id, LeaseID: leaseID, WorkKey: &workKey, Argv: []byte(`["true"]`), EnvKeys: []byte(`[]`),
		State: "RUNNING", CreatedAt: time.Now().UTC(),
	}); err != nil {
		f.t.Fatalf("create exec: %v", err)
	}
	return id
}

func (f *offlineFleet) leaseRow(id string) store.Lease {
	f.t.Helper()
	l, err := f.q.GetLease(f.ctx, id)
	if err != nil {
		f.t.Fatalf("get lease %s: %v", id, err)
	}
	return l
}

func (f *offlineFleet) execRow(id string) store.LeaseExec {
	f.t.Helper()
	e, err := f.q.GetLeaseExec(f.ctx, id)
	if err != nil {
		f.t.Fatalf("get exec %s: %v", id, err)
	}
	return e
}

func (f *offlineFleet) lostNames(targetID string) []string {
	f.t.Helper()
	rows, err := f.q.ListLostWorkVolumesByTarget(f.ctx, targetID)
	if err != nil {
		f.t.Fatalf("list lost volumes: %v", err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.VolumeName)
	}
	return out
}

func (f *offlineFleet) estate(targetID string) (purges, workVolumes []string, leases []string) {
	f.t.Helper()
	frame, err := f.svc.EstateOf(f.ctx, targetID)
	if err != nil {
		f.t.Fatalf("estate: %v", err)
	}
	for _, l := range frame["leases"].([]map[string]any) {
		leases = append(leases, l["leaseId"].(string))
	}
	return frame["purges"].([]string), frame["workVolumes"].([]string), leases
}

func (f *offlineFleet) audit(targetID string) []targets.TargetAuditView {
	f.t.Helper()
	rows, err := f.svc.ListAudit(f.ctx, &targetID, nil, 1000)
	if err != nil {
		f.t.Fatalf("list audit: %v", err)
	}
	return rows
}

func countOps(rows []targets.TargetAuditView, op string) int {
	n := 0
	for _, r := range rows {
		if r.Operation == op {
			n++
		}
	}
	return n
}

// TestOfflineTargetFreesAPurgingVolume is the reproduction: a volume already being purged on a
// target that went away was skipped, so its request could never be held again until the node
// came back. Now it is deleted, a lost row purges it on the node, and the hold lands elsewhere.
func TestOfflineTargetFreesAPurgingVolume(t *testing.T) {
	f := newOfflineFleet(t)
	held, err := f.hold("rel-rr-x", &f.lab)
	if err != nil || allocDeref(held.TargetName) != "lab" {
		t.Fatalf("hold on lab = %+v, %v", held, err)
	}
	if _, _, err := f.svc.PurgeWorkVolume(f.ctx, admitRelease, "rel-rr-x", false); err != nil {
		t.Fatalf("purge: %v", err)
	}
	dropped := f.drop(f.lab)

	// Inside the grace nothing moves, and the hold still answers "being purged".
	if early := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace-time.Second)); !early.Empty() {
		t.Fatalf("a tick inside the grace did %+v", early)
	}
	_, err = f.hold("rel-rr-x", nil)
	wantCode(t, err, syserr.WorkVolumeInUse)

	swept := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace+time.Second))
	want := targets.LostWorkVolume{TargetID: f.lab, OwnerApp: admitRelease, WorkKey: "rel-rr-x", VolumeName: held.VolumeName}
	if len(swept.Lost) != 1 || swept.Lost[0] != want || !slices.Equal(swept.Offline, []string{f.lab}) {
		t.Fatalf("swept = %+v, want %+v lost on lab", swept, want)
	}
	if _, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: "rel-rr-x"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the purging volume's row is still there: %v", err)
	}
	if lost := f.lostNames(f.lab); !slices.Equal(lost, []string{held.VolumeName}) {
		t.Fatalf("lost rows on lab = %v, want %s", lost, held.VolumeName)
	}

	again, err := f.hold("rel-rr-x", nil)
	if err != nil {
		t.Fatalf("hold after the tick: %v", err)
	}
	if allocDeref(again.TargetName) != "lab-2" || again.VolumeName != targets.WorkVolumeName("rel-rr-x", f.lab2) {
		t.Fatalf("held again as %+v, want on lab-2", again)
	}
	if purges, _, _ := f.estate(f.lab); !slices.Contains(purges, held.VolumeName) {
		t.Fatalf("lab's estate purges %v, want the lost %s", purges, held.VolumeName)
	}
	if n := countOps(f.audit(f.lab), targets.AuditWorkVolumeLost); n != 1 {
		t.Fatalf("WORK_VOLUME_LOST audit rows = %d, want 1", n)
	}
}

// TestOfflineTargetGivesUpItsReleaseWork: a request held on lab with a step RUNNING, a step
// QUEUED, its command and a preparer's command in its directory. lab goes away past the grace.
func TestOfflineTargetGivesUpItsReleaseWork(t *testing.T) {
	f := newOfflineFleet(t)
	held, err := f.hold("rel-rr-1", &f.lab)
	if err != nil || allocDeref(held.TargetName) != "lab" {
		t.Fatalf("hold on lab = %+v, %v", held, err)
	}
	wk := "rel-rr-1"
	preparerRole := apigen.LeaseRolePreparer.String()
	step := f.lease("RELEASE", admitRelease, "rel-rr-1-step", &wk, &f.lab, nil, "RUNNING")
	queued := f.lease("RELEASE", admitRelease, "rel-rr-1-big", &wk, nil, nil, "QUEUED")
	preparer := f.lease("RELEASE", "qits-preparer", "preparer", nil, &f.lab, &preparerRole, "RUNNING")
	// Another type's lease on the same target is the absent deadline's, not this sweep's.
	ws := f.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &f.lab, nil, "RUNNING")
	stepCmd := f.command(step, wk)
	preparerCmd := f.command(preparer, wk)
	foreignCmd := f.command(ws, wk)
	dropped := f.drop(f.lab)

	swept := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace+time.Second))
	if len(swept.Lost) != 1 || swept.Lost[0].VolumeName != held.VolumeName {
		t.Fatalf("lost = %+v, want %s", swept.Lost, held.VolumeName)
	}
	if got, want := slices.Sorted(slices.Values(swept.Ended)), slices.Sorted(slices.Values([]string{step, queued})); !slices.Equal(got, want) {
		t.Fatalf("ended = %v, want the step and the queued one %v", got, want)
	}
	if got, want := slices.Sorted(slices.Values(swept.FailedExecs)), slices.Sorted(slices.Values([]string{stepCmd, preparerCmd})); !slices.Equal(got, want) {
		t.Fatalf("failed execs = %v, want %v", got, want)
	}

	// The volume is lost, with a lost row at once: no purge by the owner needed for the node to
	// be told to remove it.
	vol, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: wk})
	if err != nil || vol.LostAt == nil || vol.LostDetail == nil || !strings.HasPrefix(*vol.LostDetail, "target lab offline since ") {
		t.Fatalf("volume after the tick = %+v, %v; want lost", vol, err)
	}
	if lost := f.lostNames(f.lab); !slices.Equal(lost, []string{held.VolumeName}) {
		t.Fatalf("lost rows on lab = %v", lost)
	}
	_, err = f.hold(wk, nil)
	wantCode(t, err, syserr.WorkVolumeLost)

	for _, id := range []string{step, queued} {
		l := f.leaseRow(id)
		if l.State != "ENDED" || l.EndedAt == nil || l.Detail == nil || !strings.HasPrefix(*l.Detail, "lost: target lab offline since ") {
			t.Fatalf("lease %s = %s %v, want ENDED lost", l.OwnerRef, l.State, l.Detail)
		}
		if !f.outbox.published("TargetLeaseChanged", "leaseId", id, "ENDED") {
			t.Fatalf("no TargetLeaseChanged ENDED for %s", l.OwnerRef)
		}
	}
	for _, id := range []string{preparer, ws} {
		if l := f.leaseRow(id); l.State != "RUNNING" {
			t.Fatalf("lease %s = %s, want RUNNING", l.OwnerRef, l.State)
		}
	}
	for _, id := range []string{stepCmd, preparerCmd} {
		e := f.execRow(id)
		if e.State != "FAILED" || e.EndedAt == nil || e.Detail == nil || !strings.HasPrefix(*e.Detail, "lost: ") {
			t.Fatalf("exec = %s %v, want FAILED lost", e.State, e.Detail)
		}
		if !f.outbox.published("TargetExecChanged", "execId", id, "FAILED") {
			t.Fatalf("no TargetExecChanged FAILED for exec %s", id)
		}
	}
	if e := f.execRow(foreignCmd); e.State != "RUNNING" {
		t.Fatalf("another owner's command = %s, want RUNNING", e.State)
	}

	audit := f.audit(f.lab)
	if n := countOps(audit, targets.AuditLeaseLost); n != 2 {
		t.Fatalf("LEASE_LOST audit rows = %d, want 2", n)
	}
	for _, r := range audit {
		if r.Actor != targets.SystemActor {
			t.Fatalf("audit actor = %s, want %s", r.Actor, targets.SystemActor)
		}
		switch r.Operation {
		case targets.AuditWorkVolumeLost:
			args := object(r.Args)
			if r.Resource == nil || *r.Resource != held.VolumeName || r.Outcome != "LOST" ||
				args["ownerApp"] != admitRelease || args["workKey"] != wk {
				t.Fatalf("WORK_VOLUME_LOST row = %+v", r)
			}
		case targets.AuditLeaseLost:
			args := object(r.Args)
			if r.LeaseID == nil || r.Outcome != "ENDED" || args["to"] != "ENDED" ||
				(*r.LeaseID == step && args["from"] != "RUNNING") || (*r.LeaseID == queued && args["from"] != "QUEUED") {
				t.Fatalf("LEASE_LOST row = %+v", r)
			}
		}
	}
	if n := countOps(audit, targets.AuditWorkVolumeLost); n != 1 {
		t.Fatalf("WORK_VOLUME_LOST audit rows = %d, want 1", n)
	}

	// A second tick finds nothing left to do.
	events, rows := f.outbox.count(), len(audit)
	if again := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace+30*time.Second)); !again.Empty() || len(again.Offline) != 0 {
		t.Fatalf("a second tick did %+v", again)
	}
	if n := len(f.audit(f.lab)); n != rows {
		t.Fatalf("audit rows after a second tick = %d, want %d", n, rows)
	}
	if n := f.outbox.count(); n != events {
		t.Fatalf("events after a second tick = %d, want %d", n, events)
	}

	// lab returns: its estate purges the lost volume and lists neither it nor the ended step.
	f.connect(f.lab)
	purges, workVolumes, leases := f.estate(f.lab)
	if !slices.Contains(purges, held.VolumeName) || slices.Contains(workVolumes, wk) || slices.Contains(leases, step) {
		t.Fatalf("lab's estate = purges %v, workVolumes %v, leases %v", purges, workVolumes, leases)
	}

	// The owner purges the lost volume at once; a hold pinned to lab is refused while lab still
	// holds the lost volume.
	if _, deleted, err := f.svc.PurgeWorkVolume(f.ctx, admitRelease, wk, false); err != nil || !deleted {
		t.Fatalf("purge of the lost volume = %v, %v; want deleted", deleted, err)
	}
	_, err = f.hold(wk, &f.lab)
	wantCode(t, err, syserr.ReleaseTargetUnavailable)

	// Still on the node: still purged.
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Volumes: []string{held.VolumeName}})
	if lost := f.lostNames(f.lab); !slices.Equal(lost, []string{held.VolumeName}) {
		t.Fatalf("lost rows after an inventory with the volume = %v", lost)
	}
	_, err = f.hold(wk, &f.lab)
	wantCode(t, err, syserr.ReleaseTargetUnavailable)

	// Gone from the node: the row is reaped, and the request may be held on lab again.
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{})
	if lost := f.lostNames(f.lab); len(lost) != 0 {
		t.Fatalf("lost rows after an inventory without the volume = %v", lost)
	}
	back, err := f.hold(wk, &f.lab)
	if err != nil || allocDeref(back.TargetName) != "lab" || back.VolumeName != held.VolumeName {
		t.Fatalf("hold on returned lab = %+v, %v", back, err)
	}
	purges, workVolumes, _ = f.estate(f.lab)
	if slices.Contains(purges, held.VolumeName) || !slices.Contains(workVolumes, wk) {
		t.Fatalf("lab's estate after the re-hold = purges %v, workVolumes %v", purges, workVolumes)
	}
}

// TestOfflineTargetWithoutReleaseMemoryEndsItsImageBuild: every target is swept, whatever its
// release memory.
func TestOfflineTargetWithoutReleaseMemoryEndsItsImageBuild(t *testing.T) {
	f := newOfflineFleet(t)
	builder := f.target("builder", 0)
	build := f.lease("IMAGE_BUILD", "qits-ci", "image-build-1", nil, &builder, nil, "RUNNING")
	dropped := f.drop(builder)

	swept := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace+time.Second))
	if !slices.Equal(swept.Ended, []string{build}) || len(swept.Lost) != 0 {
		t.Fatalf("swept = %+v, want the image build ended", swept)
	}
	if l := f.leaseRow(build); l.State != "ENDED" || l.Detail == nil || !strings.HasPrefix(*l.Detail, "lost: target builder offline since ") {
		t.Fatalf("image build = %s %v, want ENDED lost", l.State, l.Detail)
	}
	if n := countOps(f.audit(builder), targets.AuditLeaseLost); n != 1 {
		t.Fatalf("LEASE_LOST audit rows = %d, want 1", n)
	}
}

// TestTargetBackWithinTheGraceKeepsItsWork: a runner that reconnects in time loses nothing.
func TestTargetBackWithinTheGraceKeepsItsWork(t *testing.T) {
	f := newOfflineFleet(t)
	if _, err := f.hold("rel-rr-1", &f.lab); err != nil {
		t.Fatalf("hold: %v", err)
	}
	wk := "rel-rr-1"
	step := f.lease("RELEASE", admitRelease, "rel-rr-1-step", &wk, &f.lab, nil, "RUNNING")
	cmd := f.command(step, wk)
	dropped := f.drop(f.lab)
	f.connect(f.lab)

	if swept := f.svc.OfflineTargetsTick(f.ctx, dropped.Add(offlineGrace+time.Second)); !swept.Empty() {
		t.Fatalf("a tick on a returned target did %+v", swept)
	}
	if l := f.leaseRow(step); l.State != "RUNNING" {
		t.Fatalf("step = %s, want RUNNING", l.State)
	}
	if e := f.execRow(cmd); e.State != "RUNNING" {
		t.Fatalf("command = %s, want RUNNING", e.State)
	}
	if v, err := f.hold(wk, nil); err != nil || allocDeref(v.TargetName) != "lab" {
		t.Fatalf("hold = %+v, %v; want still on lab", v, err)
	}
}
