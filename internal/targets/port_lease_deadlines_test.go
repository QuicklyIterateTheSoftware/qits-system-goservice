package targets_test

import (
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// The lease deadlines, ported from the retired Java LeaseEndingDeadlineTest,
// LeaseEndingDisconnectTest, LeaseGrantedDeadlineTest, LeaseRequeueTest and LeaseRetentionTest.

// estateWants answers whether the latest estate sent on s names leaseID with desired.
func leaseEstateWants(s *leaseSender, leaseID, desired string) bool {
	e := s.last(protocol.TypeEstate)
	if e == nil {
		return false
	}
	for _, l := range e["leases"].([]map[string]any) {
		if l["leaseId"] == leaseID {
			return l["desired"] == desired
		}
	}
	return false
}

// aConnectedTargetIsNudgedOnceThenTheLeaseIsEndedAfterTheGrace.
func TestLeaseAConnectedTargetIsNudgedOnceThenTheLeaseIsEnded(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	id := r.lease("WORKSPACE", "qits-workspaces", "ws-9", nil, &lab, "ENDING")
	since := time.Now().UTC().Truncate(time.Second)
	r.exec("update lease set ending_since=$2 where id=$1", id, since)

	// An ENDING lease without a since is judged from the tick: never past its deadline.
	noSince := r.lease("WORKSPACE", "qits-workspaces", "ws-10", nil, &lab, "ENDING")
	r.exec("update lease set ending_since=null where id=$1", noSince)

	r.svc.EndingDeadlineTick(r.ctx, since.Add(r.cfg.Targets.EndingNudgeAfter-time.Second))
	if l := r.leaseRow(id); l.EndingNudgedAt != nil || l.State != "ENDING" {
		t.Fatalf("inside the nudge: %s nudged %v", l.State, l.EndingNudgedAt)
	}
	// Past the nudge it is nudged once: stamped, and the runner told again to remove it.
	// (Regression: the Go port's MarkLeaseEndingNudged never matched a lease never nudged.)
	s.clear()
	due := since.Add(r.cfg.Targets.EndingNudgeAfter)
	r.svc.EndingDeadlineTick(r.ctx, due)
	if l := r.leaseRow(id); l.State != "ENDING" || l.EndingNudgedAt == nil || !l.EndingNudgedAt.Equal(due) {
		t.Fatalf("nudged = %s %v", l.State, l.EndingNudgedAt)
	}
	if !leaseEstateWants(s, id, "ENDED") {
		t.Fatalf("the nudge did not tell the runner to remove it: %v", s.last(protocol.TypeEstate))
	}
	s.clear()
	r.svc.EndingDeadlineTick(r.ctx, due.Add(time.Second))
	if len(s.typed(protocol.TypeEstate)) != 0 {
		t.Fatal("a lease was nudged twice")
	}
	s.clear()
	r.svc.EndingDeadlineTick(r.ctx, since.Add(r.cfg.Targets.EndingDeadline))
	l := r.leaseRow(id)
	if l.State != "ENDED" || l.Detail == nil || !strings.HasPrefix(*l.Detail, "ending deadline (5m0s) expired") {
		t.Fatalf("after the deadline = %s %v", l.State, l.Detail)
	}
	if evs := r.outbox.named("TargetLeaseChanged"); len(evs) == 0 || evs[len(evs)-1].payload["state"] != "ENDED" {
		t.Fatalf("no TargetLeaseChanged ENDED: %+v", evs)
	}
	if !leaseEstateWants(s, noSince, "ENDED") || r.leaseRow(noSince).State != "ENDING" {
		t.Fatalf("a lease without a since = %s", r.leaseRow(noSince).State)
	}
}

// aDisconnectedTargetsLeaseIsEndedAtTheDeadlineWithoutANudge / aLeaseTheRunnerReportedGoneIsLeftAlone.
func TestLeaseADisconnectedTargetsEndingLeaseIsEndedAtTheDeadline(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	id := r.lease("WORKSPACE", "qits-workspaces", "ws-17", nil, &lab, "ENDING")
	gone := r.lease("WORKSPACE", "qits-workspaces", "ws-18", nil, &lab, "ENDED")
	since := time.Now().UTC()
	r.exec("update lease set ending_since=$2 where id=$1", id, since)
	r.svc.EndingDeadlineTick(r.ctx, since.Add(r.cfg.Targets.EndingDeadline))
	if l := r.leaseRow(id); l.State != "ENDED" {
		t.Fatalf("at the deadline = %s", l.State)
	}
	if l := r.leaseRow(gone); l.State != "ENDED" || l.Detail != nil {
		t.Fatalf("a lease already ended = %s %v", l.State, l.Detail)
	}
}

// aGrantedLeaseOfAGoneTargetIsQueuedAgainAfterTheGrace / onlyAGrantedLeaseWithoutAWorkKeyIsQueuedAgain.
func TestLeaseAGrantedLeaseOfAGoneTargetIsQueuedAgainAfterTheGrace(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.connect(lab)
	granted := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "GRANTED")
	keyed := r.lease("WORKSPACE", "qits-workspaces", "ws-2", leasePtr("ws-2"), &lab, "GRANTED")
	r.drop(lab)
	dropped := *r.reg.AbsentSince(r.ctx, lab)
	r.svc.Close() // no pass writes its own detail over the requeue's

	r.svc.EndingDeadlineTick(r.ctx, dropped.Add(r.cfg.Targets.ReconnectGrace-time.Second))
	if l := r.leaseRow(granted); l.State != "GRANTED" {
		t.Fatalf("inside the grace = %s", l.State)
	}
	r.svc.EndingDeadlineTick(r.ctx, dropped.Add(r.cfg.Targets.ReconnectGrace+time.Second))
	l := r.leaseRow(granted)
	if l.State != "QUEUED" || l.TargetID != nil || l.GrantedAt != nil || l.AvoidTargetID != nil ||
		allocDeref(l.Detail) != "target disconnected past reconnect grace" {
		t.Fatalf("requeued = %+v", l)
	}
	if k := r.leaseRow(keyed); k.State != "GRANTED" {
		t.Fatalf("a granted lease with a work key = %s, want left alone", k.State)
	}
}

// aReleaseLeaseOnAConnectedSilentRunnerIsNudgedThenItsTargetQuarantinedAndTheLeaseFailed;
// aCiLeaseOnAConnectedSilentRunnerIsQueuedAgainAvoidingThatTarget;
// aLeaseThatReportedStartingWithADetailIsLeftAlone (LeaseGrantedDeadlineTest).
func TestLeaseAGrantedLeaseItsConnectedRunnerNeverStartedQuarantinesTheTarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	s := r.connect(lab)
	wk := "rel-rr-1"
	step := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab, "GRANTED")
	ws := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "GRANTED")
	starting := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "GRANTED")
	r.exec("update lease set detail='pulling image' where id=$1", starting)
	grantedAt := r.leaseRow(step).GrantedAt
	r.svc.Close() // no pass writes its own detail over the requeue's

	r.svc.EndingDeadlineTick(r.ctx, grantedAt.Add(r.cfg.Targets.GrantedDeadline-time.Second))
	if r.leaseRow(step).State != "GRANTED" || r.targetRow(lab).QuarantinedAt != nil {
		t.Fatal("inside the granted deadline something moved")
	}
	now := grantedAt.Add(r.cfg.Targets.GrantedDeadline + time.Second)
	r.svc.EndingDeadlineTick(r.ctx, now)
	det := "target runner did not start lease within 10m0s"
	if l := r.leaseRow(step); l.State != "FAILED" || *l.Detail != det || l.EndedAt == nil {
		t.Fatalf("the release step = %s %v", l.State, l.Detail)
	}
	if l := r.leaseRow(ws); l.State != "QUEUED" || l.AvoidTargetID == nil || *l.AvoidTargetID != lab || allocDeref(l.Detail) != det {
		t.Fatalf("the workspace = %s avoid %v: %s", l.State, l.AvoidTargetID, allocDeref(l.Detail))
	}
	if l := r.leaseRow(starting); l.State != "GRANTED" {
		t.Fatalf("a lease that reported STARTING = %s", l.State)
	}
	tr := r.targetRow(lab)
	if tr.QuarantinedAt == nil || *tr.QuarantineReason != det || tr.UnstartedLeaseID == nil || tr.UnstartedLeaseAt == nil {
		t.Fatalf("target = quarantined %v reason %v unstarted %v", tr.QuarantinedAt, tr.QuarantineReason, tr.UnstartedLeaseID)
	}
	if n := len(s.typed(protocol.TypeQuarantined)); n != 1 {
		t.Fatalf("quarantined frames = %d, want 1", n)
	}
	v, _ := r.svc.GetTargetView(r.ctx, lab)
	if v.UnstartedLease == nil || v.UnstartedLease.LeaseID != *tr.UnstartedLeaseID {
		t.Fatalf("the view's unstarted lease = %+v", v.UnstartedLease)
	}
}

// Avoiding a target does not keep a lease off the only one with room, so a pass that sees the lease
// queued again must see its target quarantined.
func TestLeaseAnUnstartedLeasesTargetIsQuarantinedBeforeTheLeaseIsQueuedAgain(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	ws := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "GRANTED")
	due := r.leaseRow(ws).GrantedAt.Add(r.cfg.Targets.GrantedDeadline)

	settled := false
	s.nextEstate(func() {
		settled = true
		if r.leaseRow(ws).State != "QUEUED" || r.targetRow(lab).QuarantinedAt == nil {
			t.Error("the lease could be granted back to its target")
		}
	})
	r.svc.EndingDeadlineTick(r.ctx, due)
	if l := r.leaseRow(ws); l.State != "QUEUED" || !settled {
		t.Fatalf("the workspace = %s, looked at when it was settled: %v", l.State, settled)
	}
}

// A lease that reports STARTING after the tick listed it does not quarantine its target.
func TestLeaseALeaseStartedDuringTheTickQuarantinesNothing(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	silent, lab := r.target("silent", 0), r.target("lab", 0)
	s := r.connect(silent)
	r.connect(lab)
	first := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &silent, "GRANTED")
	starting := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "GRANTED")
	due := r.leaseRow(starting).GrantedAt.Add(r.cfg.Targets.GrantedDeadline)

	s.nextEstate(func() { r.exec("update lease set detail='pulling image' where id=$1", starting) })
	r.svc.EndingDeadlineTick(r.ctx, due)
	if l := r.leaseRow(first); l.State != "QUEUED" || r.targetRow(silent).QuarantinedAt == nil {
		t.Fatalf("the silent target's lease = %s", l.State)
	}
	if l := r.leaseRow(starting); l.State != "GRANTED" || r.targetRow(lab).QuarantinedAt != nil {
		t.Fatalf("the starting lease = %s, its target quarantined for %v", l.State, r.targetRow(lab).QuarantineReason)
	}
}

// aLeaseOnATargetNoConnectionServesIsSettledAtTheDeadlineAndQuarantinesNothing: a target that is
// not connected is left to the absent deadline.
func TestLeaseAGrantedLeaseOfADisconnectedTargetQuarantinesNothing(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	wk := "rel-rr-1"
	step := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab, "GRANTED")
	grantedAt := r.leaseRow(step).GrantedAt
	r.svc.EndingDeadlineTick(r.ctx, grantedAt.Add(r.cfg.Targets.GrantedDeadline+time.Second))
	if r.targetRow(lab).QuarantinedAt != nil {
		t.Fatal("a disconnected target was quarantined")
	}
	// The absent deadline (from the process start) failed the step instead.
	if l := r.leaseRow(step); l.State != "FAILED" || !strings.HasPrefix(*l.Detail, "target absent since ") {
		t.Fatalf("the step = %s %v", l.State, l.Detail)
	}
}

// aTargetGonePastTheAbsentDeadlineHasItsRunningLeaseFailedAndItsEndingOneEnded;
// aTargetGonePastTheAbsentDeadlineKeepsItsWorkspaceDeskAndAgentLeasesRunning;
// aTargetThatReconnectsInsideTheAbsentDeadlineKeepsItsRunningLease.
func TestLeaseATargetGonePastTheAbsentDeadlineHasItsReleaseWorkSettled(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	r.connect(lab)
	wk := "rel-rr-1"
	step := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab, "RUNNING")
	build := r.lease("IMAGE_BUILD", "qits-ci", "img-1", &wk, &lab, "RUNNING")
	grantedKeyed := r.lease("RELEASE", leaseRelease, "rel-rr-1-next", &wk, &lab, "GRANTED")
	r.exec("update lease set detail='pulling' where id=$1", grantedKeyed)
	ws := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")
	exited := r.lease("RELEASE", leaseRelease, "rel-rr-1-done", &wk, &lab, "EXITED")
	preparer := r.lease("RELEASE", leaseRelease, "preparer-lab", nil, &lab, "RUNNING")
	r.exec("update lease set role=$2 where id=$1", preparer, apigen.LeaseRolePreparer.String())
	ending := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "ENDING")
	r.drop(lab)
	since := *r.reg.AbsentSince(r.ctx, lab)
	due := since.Add(r.cfg.Targets.AbsentDeadline)
	// ENDING recently enough that its own deadline has not passed when the absent one does.
	r.exec("update lease set ending_since=$2 where id=$1", ending, due.Add(-time.Minute))

	r.svc.EndingDeadlineTick(r.ctx, due.Add(-time.Second))
	if r.leaseRow(step).State != "RUNNING" {
		t.Fatal("inside the absent deadline the step was settled")
	}
	r.svc.EndingDeadlineTick(r.ctx, due)
	for id, want := range map[string]string{
		step: "FAILED", build: "FAILED", grantedKeyed: "FAILED", ending: "ENDED",
		ws: "RUNNING", exited: "EXITED", preparer: "RUNNING",
	} {
		l := r.leaseRow(id)
		if l.State != want {
			t.Fatalf("lease %s = %s, want %s", l.OwnerRef, l.State, want)
		}
		if want == "FAILED" || want == "ENDED" {
			if l.Detail == nil || !strings.HasPrefix(*l.Detail, "target absent since ") || l.EndedAt == nil {
				t.Fatalf("lease %s detail = %v", l.OwnerRef, l.Detail)
			}
		}
	}

	// Reconnected: a later tick settles nothing more.
	still := r.lease("RELEASE", leaseRelease, "rel-rr-2-step", leasePtr("rel-rr-2"), &lab, "RUNNING")
	r.connect(lab)
	r.svc.EndingDeadlineTick(r.ctx, due.Add(time.Hour))
	if l := r.leaseRow(still); l.State != "RUNNING" {
		t.Fatalf("a lease of a reconnected target = %s", l.State)
	}
}

// anEndedLeasePastItsRetentionIsCollectedForEveryOwner / anEndedLeaseWithoutAnEndedAtIsJudgedByWhenItWasAskedFor.
func TestLeaseAnEndedLeasePastItsRetentionIsCollected(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	now := time.Now().UTC()
	old := r.lease("WORKSPACE", "qits-workspaces", "ws-old", nil, nil, "ENDED")
	r.exec("update lease set ended_at=$2 where id=$1", old, now.Add(-31*24*time.Hour))
	noEnd := r.lease("WORKSPACE", "qits-workspaces", "ws-asked", nil, nil, "ENDED")
	r.exec("update lease set requested_at=$2 where id=$1", noEnd, now.Add(-31*24*time.Hour))
	recent := r.lease("WORKSPACE", "qits-workspaces", "ws-new", nil, nil, "ENDED")
	r.exec("update lease set ended_at=$2 where id=$1", recent, now.Add(-24*time.Hour))
	// A workspace's lease goes after 7 days, a release's after 30.
	week := r.lease("WORKSPACE", "qits-workspaces", "ws-week", nil, nil, "ENDED")
	r.exec("update lease set ended_at=$2 where id=$1", week, now.Add(-8*24*time.Hour))
	release := r.lease("RELEASE", leaseRelease, "rel-week", nil, nil, "ENDED")
	r.exec("update lease set ended_at=$2 where id=$1", release, now.Add(-29*24*time.Hour))
	oldRelease := r.lease("RELEASE", leaseRelease, "rel-old", nil, nil, "ENDED")
	r.exec("update lease set ended_at=$2 where id=$1", oldRelease, now.Add(-31*24*time.Hour))
	live := r.lease("WORKSPACE", "qits-workspaces", "ws-live", nil, &lab, "RUNNING")

	r.svc.RetentionTick(r.ctx, now)
	for id, wantGone := range map[string]bool{old: true, noEnd: true, week: true, oldRelease: true, release: false, recent: false, live: false} {
		_, err := r.q.GetLease(r.ctx, id)
		if gone := err != nil; gone != wantGone {
			t.Fatalf("lease %s gone = %v, want %v", id, gone, wantGone)
		}
	}
}

// TestAbandonLeaseFailedCommitDoesNotPublish verifies that when UpdateLease succeeds inside the
// transaction but tx.Commit fails (simulated via a deferred constraint trigger),
// EndingDeadlineTick does not publish TargetLeaseChanged or mark the lease FAILED.
func TestAbandonLeaseFailedCommitDoesNotPublish(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	r.connect(lab)
	wk := "rel-rr-commit"
	step := r.lease("RELEASE", leaseRelease, "rel-rr-commit-step", &wk, &lab, "RUNNING")
	r.drop(lab)
	since := *r.reg.AbsentSince(r.ctx, lab)
	due := since.Add(r.cfg.Targets.AbsentDeadline)

	r.exec(`
		CREATE OR REPLACE FUNCTION fail_lease_commit() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'simulated deferred commit failure';
		END;
		$$ LANGUAGE plpgsql;

		CREATE CONSTRAINT TRIGGER trg_fail_lease_commit
		AFTER UPDATE ON lease
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION fail_lease_commit();
	`)

	r.svc.EndingDeadlineTick(r.ctx, due)
	if evs := r.outbox.named("TargetLeaseChanged"); len(evs) != 0 {
		t.Fatalf("TargetLeaseChanged was published despite failed commit: %+v", evs)
	}
	if l := r.leaseRow(step); l.State != "RUNNING" {
		t.Fatalf("lease state = %s, want RUNNING", l.State)
	}
}
