package targets_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

const admitRelease = "qits-release"

// admission is the fleet of 2026-12-17 17:22 CET (qits-4049): three release
// targets with their release memory, all connected, and a request estimate
// of 9000 MB (no request ended yet, so every one counts at the image-build
// figure). ws-proof runs 2 requests at once, workstation 3, qits-laptop 1.
type admission struct {
	t       *testing.T
	ctx     context.Context
	pool    *db.Pool
	q       *store.Queries
	svc     *targets.Service
	wsProof string
	station string
	laptop  string
}

func newAdmission(t *testing.T) *admission {
	t.Helper()
	ctx := context.Background()
	pool := testkit.OpenDB(t)
	q := store.New(pool.Pool)
	reg := runner.NewRegistry(2*time.Minute, time.Minute, 30*time.Second, targets.NewDBDroppedStore(q), slog.Default())
	cfg := config.FromEnv()
	cfg.Domain = "wohlben.eu"
	cfg.Targets.ReleaseImageBuildMemory = 9000
	cfg.Targets.ReleaseProvisionGrace = 10 * time.Minute
	cfg.Targets.ReleaseIdleMemory = "128m"
	svc := targets.NewService(
		pool.Pool, cfg, reg,
		runner.NewHealthManager(reg, 5*time.Second),
		runner.NewDockerManager(reg, 5*time.Second),
		runner.NewExecManager(reg, 5*time.Second),
		runner.NewImageBuildManager(reg, 5*time.Second),
		runner.NewSignInManager(reg, 5*time.Second),
		runner.NewAddresses(cfg), runner.NewPins(cfg),
		runner.NewInstallScript(runner.NewAddresses(cfg), runner.NewPins(cfg)),
		nil, nil, targets.NewEvents(nil, nil, slog.Default()), nil, slog.Default(),
	)
	t.Cleanup(svc.Close)
	a := &admission{t: t, ctx: ctx, pool: pool, q: q, svc: svc}
	a.wsProof = a.target(reg, "ws-proof", 20000)
	a.station = a.target(reg, "workstation", 32000)
	a.laptop = a.target(reg, "qits-laptop", 13000)
	return a
}

// target declares a connected target offering releaseMB of release memory.
func (a *admission) target(reg *runner.Registry, name string, releaseMB int) string {
	a.t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	if _, err := a.q.CreateTarget(a.ctx, store.CreateTargetParams{
		ID: id, Name: name, SlotsTotal: 4, SlotsReported: ptrInt32(4), CreatedAt: now.Add(-24 * time.Hour),
	}); err != nil {
		a.t.Fatalf("create target %s: %v", name, err)
	}
	client := "target-runner-client-" + name
	if _, err := a.q.UpdateTargetRegistered(a.ctx, store.UpdateTargetRegisteredParams{ID: id, ClientID: &client, RegisteredAt: &now}); err != nil {
		a.t.Fatalf("register target %s: %v", name, err)
	}
	if _, err := a.pool.Exec(a.ctx, "update target set max_release_memory=$2 where id=$1", id, releaseMB); err != nil {
		a.t.Fatalf("set release memory of %s: %v", name, err)
	}
	conn := "conn-" + name
	reg.Register(id, client, &fakeSender{id: conn})
	reg.MarkGreeted(a.ctx, conn, "2026.1217.110530", nil, "")
	if !reg.Connected(id) {
		a.t.Fatalf("target %s is not connected", name)
	}
	return id
}

// volume holds request workKey's volume on targetID, held heldAgo ago.
func (a *admission) volume(workKey, targetID string, heldAgo time.Duration) {
	a.t.Helper()
	if _, err := a.q.CreateWorkVolume(a.ctx, store.CreateWorkVolumeParams{
		OwnerApp: admitRelease, WorkKey: workKey, TargetID: targetID,
		VolumeName: targets.WorkVolumeName(workKey, targetID), CreatedAt: time.Now().UTC().Add(-heldAgo),
	}); err != nil {
		a.t.Fatalf("hold volume %s: %v", workKey, err)
	}
}

// lease puts a RELEASE lease of workKey on targetID in state, asked for
// askedAgo ago, holding mb of release memory.
func (a *admission) lease(workKey, ownerRef, targetID, state string, askedAgo time.Duration, mb int32) {
	a.t.Helper()
	id := ids.New().String()
	asked := time.Now().UTC().Add(-askedAgo)
	if _, err := a.q.CreateLease(a.ctx, store.CreateLeaseParams{
		ID: id, SlotType: "RELEASE", OwnerApp: admitRelease, OwnerRef: ownerRef, WorkKey: &workKey,
		State: state, TargetID: &targetID, ReleaseMemory: &mb, RequestedAt: asked,
		Spec:     []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images/maven:2026.1","limits":{"memory":"4000m"}}`),
		SpecHash: ptrStr("h-" + ownerRef),
	}); err != nil {
		a.t.Fatalf("create lease %s: %v", ownerRef, err)
	}
	if _, err := a.pool.Exec(a.ctx, "update lease set granted_at=$2, started_at=$2 where id=$1", id, asked); err != nil {
		a.t.Fatalf("start lease %s: %v", ownerRef, err)
	}
}

// at17_22 is the estate just before rel-qsyss-rr-66 resumed: ws-proof runs
// qlana-rr-63 (6000 MB) and qsygs-rr-4 (a container at 0 MB), so it holds
// as many requests as it runs at once; qaged-rr-27 and qsyss-rr-66 waited
// at a gate there, their containers ended, and count nowhere. workstation
// runs qmais-rr-49 and qplam-rr-51 and has one free place; qits-laptop runs
// nothing.
func (a *admission) at17_22() {
	a.volume("rel-qlana-rr-63", a.wsProof, 13*time.Minute)
	a.lease("rel-qlana-rr-63", "rel-qlana-rr-63-c1", a.wsProof, "ENDED", 13*time.Minute, 0)
	a.lease("rel-qlana-rr-63", "rel-qlana-rr-63-c2", a.wsProof, "RUNNING", 8*time.Minute, 6000)
	a.volume("rel-qsygs-rr-4", a.wsProof, 3*time.Minute)
	a.lease("rel-qsygs-rr-4", "rel-qsygs-rr-4-c1", a.wsProof, "RUNNING", 2*time.Minute, 0)
	a.volume("rel-qaged-rr-27", a.wsProof, 13*time.Minute)
	a.lease("rel-qaged-rr-27", "rel-qaged-rr-27-c1", a.wsProof, "ENDED", 13*time.Minute, 0)
	a.volume("rel-qsyss-rr-66", a.wsProof, 70*time.Minute)
	a.lease("rel-qsyss-rr-66", "rel-qsyss-rr-66-c0", a.wsProof, "ENDED", 60*time.Minute, 0)
	a.volume("rel-qmais-rr-49", a.station, 20*time.Minute)
	a.lease("rel-qmais-rr-49", "rel-qmais-rr-49-c2", a.station, "RUNNING", 12*time.Minute, 5312)
	a.volume("rel-qplam-rr-51", a.station, 15*time.Minute)
	a.lease("rel-qplam-rr-51", "rel-qplam-rr-51-c11", a.station, "RUNNING", 14*time.Minute, 5248)
}

func (a *admission) releaseMemory(targetID string) targets.TargetReleaseMemoryView {
	a.t.Helper()
	v, err := a.svc.GetTargetView(a.ctx, targetID)
	if err != nil {
		a.t.Fatalf("target view: %v", err)
	}
	if v.ReleaseMemory == nil {
		a.t.Fatalf("target %s offers no release memory", targetID)
	}
	return *v.ReleaseMemory
}

func (a *admission) startContainer(workKey, ownerRef string) error {
	zero := 0
	_, err := a.svc.CreateLease(a.ctx, admitRelease, targets.CreateLeaseInput{
		SlotType: "RELEASE", OwnerRef: ownerRef, WorkKey: &workKey, ReleaseMemory: &zero,
		Spec: map[string]any{"image": "registry.qits.wohlben.eu/qits/build-images/maven:2026.1"},
	})
	return err
}

func (a *admission) hold(workKey string, on *string, force bool) (targets.WorkVolumeView, error) {
	v, _, err := a.svc.HoldWorkVolume(a.ctx, admitRelease, workKey, on, force, nil)
	return v, err
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

// TestResumedRequestGetsNoContainerOnItsFullNode replays 17:22:08: the
// request whose volume ws-proof held resumed from a gate while ws-proof ran
// as many requests as it builds at once. Its container is refused there, so
// qits-release moves it or puts it back in the queue (qits-4037).
func TestResumedRequestGetsNoContainerOnItsFullNode(t *testing.T) {
	a := newAdmission(t)
	a.at17_22()

	ws := a.releaseMemory(a.wsProof)
	if ws.RequestsAtOnce != 2 || ws.Provisioned != 2 || ws.RequestsFree != 0 {
		t.Fatalf("ws-proof release memory = %+v, want 2 at once, 2 provisioned, 0 free", ws)
	}
	if st := a.releaseMemory(a.station); st.RequestsAtOnce != 3 || st.Provisioned != 2 || st.RequestsFree != 1 {
		t.Fatalf("workstation release memory = %+v, want 3 at once, 2 provisioned, 1 free", st)
	}
	if lp := a.releaseMemory(a.laptop); lp.RequestsAtOnce != 1 || lp.Provisioned != 0 || lp.RequestsFree != 1 {
		t.Fatalf("qits-laptop release memory = %+v, want 1 at once, 0 provisioned, 1 free", lp)
	}

	wantCode(t, a.startContainer("rel-qsyss-rr-66", "rel-qsyss-rr-66-c1"), syserr.ReleaseTargetUnavailable)
	wantCode(t, a.startContainer("rel-qaged-rr-27", "rel-qaged-rr-27-c2"), syserr.ReleaseTargetUnavailable)
	if ws := a.releaseMemory(a.wsProof); ws.Provisioned != 2 {
		t.Fatalf("ws-proof holds %d requests after the refused resumes, want 2", ws.Provisioned)
	}

	// A request that counts on ws-proof already gets its next container.
	if err := a.startContainer("rel-qsygs-rr-4", "rel-qsygs-rr-4-c2"); err != nil {
		t.Fatalf("a counted request's next container: %v", err)
	}
}

// TestHoldPlacesOnlyWithinTheBound: a hold that names a full node is
// refused unless forced (qits-4022); one that names none goes to a node with
// a free place; with every node full it waits in the queue
// (RELEASE_TARGETS_BUSY, qits-3950).
func TestHoldPlacesOnlyWithinTheBound(t *testing.T) {
	a := newAdmission(t)
	a.at17_22()

	wantCode(t, holdErr(a.hold("rel-moves-rr-1", &a.wsProof, false)), syserr.ReleaseTargetUnavailable)

	first, err := a.hold("rel-new-rr-1", nil, false)
	if err != nil {
		t.Fatalf("first hold: %v", err)
	}
	second, err := a.hold("rel-new-rr-2", nil, false)
	if err != nil {
		t.Fatalf("second hold: %v", err)
	}
	placed := map[string]bool{allocDeref(first.TargetName): true, allocDeref(second.TargetName): true}
	if !placed["workstation"] || !placed["qits-laptop"] {
		t.Fatalf("holds went to %s and %s, want workstation and qits-laptop (ws-proof is full)",
			allocDeref(first.TargetName), allocDeref(second.TargetName))
	}
	for _, id := range []string{a.wsProof, a.station, a.laptop} {
		if rm := a.releaseMemory(id); rm.Provisioned > rm.RequestsAtOnce {
			t.Fatalf("target %s holds %d requests, runs %d at once", id, rm.Provisioned, rm.RequestsAtOnce)
		}
	}

	wantCode(t, holdErr(a.hold("rel-new-rr-3", nil, false)), syserr.ReleaseTargetsBusy)
	wantCode(t, holdErr(a.hold("rel-new-rr-3", &a.station, false)), syserr.ReleaseTargetUnavailable)

	forced, err := a.hold("rel-forced-rr-1", &a.wsProof, true)
	if err != nil || allocDeref(forced.TargetName) != "ws-proof" {
		t.Fatalf("forced hold on ws-proof = %+v, %v; want it there", forced, err)
	}
}

// TestGatedVolumeCountsNowhere: a volume whose container ended at a gate
// counts on no node, even inside the provision grace; one no lease mounted
// yet counts for the grace only (the Java service's rule).
func TestGatedVolumeCountsNowhere(t *testing.T) {
	a := newAdmission(t)
	a.volume("rel-gated-rr-1", a.laptop, 2*time.Minute)
	a.lease("rel-gated-rr-1", "rel-gated-rr-1-c1", a.laptop, "ENDED", time.Minute, 0)
	if lp := a.releaseMemory(a.laptop); lp.Provisioned != 0 {
		t.Fatalf("a gated volume counts: laptop holds %d", lp.Provisioned)
	}
	a.volume("rel-fresh-rr-1", a.laptop, 2*time.Minute)
	if lp := a.releaseMemory(a.laptop); lp.Provisioned != 1 {
		t.Fatalf("a fresh volume does not count: laptop holds %d", lp.Provisioned)
	}
	a.volume("rel-stale-rr-1", a.station, 11*time.Minute)
	if st := a.releaseMemory(a.station); st.Provisioned != 0 {
		t.Fatalf("a volume past the grace with no lease counts: workstation holds %d", st.Provisioned)
	}
}

func holdErr(_ targets.WorkVolumeView, err error) error { return err }

// TestEstimateLeavesIdlePeaksOutBeforeCounting: the estimate reads the newest
// 20 peaks above the idle hold (qits-4016). Peaks at the idle hold are left
// out before the count is taken, so they never stand in for the fallback
// figure and move how many requests a node runs at once.
func TestEstimateLeavesIdlePeaksOutBeforeCounting(t *testing.T) {
	a := newAdmission(t)
	now := time.Now().UTC()
	for i := 0; i < 20; i++ {
		a.peak(fmt.Sprintf("rel-heavy-rr-%d", i), 3000, now.Add(-time.Hour-time.Duration(i)*time.Minute))
	}
	for i := 0; i < 8; i++ {
		a.peak(fmt.Sprintf("rel-idle-rr-%d", i), 100, now.Add(-time.Duration(i)*time.Minute))
	}
	if ws := a.releaseMemory(a.wsProof); ws.RequestsAtOnce != 6 {
		t.Fatalf("ws-proof runs %d requests at once, want 6 (20000 MB over a 3000 MB estimate)", ws.RequestsAtOnce)
	}
}

func (a *admission) peak(workKey string, mb int32, purgedAt time.Time) {
	a.t.Helper()
	if err := a.q.UpsertReleaseRequestPeak(a.ctx, store.UpsertReleaseRequestPeakParams{
		OwnerApp: admitRelease, WorkKey: workKey, TargetID: a.wsProof, PeakReleaseMemory: mb, PurgedAt: purgedAt,
	}); err != nil {
		a.t.Fatalf("peak %s: %v", workKey, err)
	}
}
