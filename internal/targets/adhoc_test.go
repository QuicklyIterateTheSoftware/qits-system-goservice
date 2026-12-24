package targets_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// ADHOC leases (qits-4754): no target runs them, their holder's CLI does.

const (
	adhocOwner    = "qits-workspaces-goservice"
	adhocHolder   = "7d6f0a52-aaaa-4000-8000-000000000001"
	adhocClaimant = "cli-installation-secret"
	adhocToken    = "qits_tok_adhoc"
	adhocImage    = "registry.qits.wohlben.eu/qits/workspace:2026.1"
)

func adhocInput(ref string) targets.CreateLeaseInput {
	return targets.CreateLeaseInput{
		SlotType: "ADHOC", OwnerRef: ref, WorkKey: leasePtr("ws-" + ref), Holder: leasePtr(adhocHolder),
		Spec: map[string]any{"image": adhocImage, "env": map[string]any{"QITS_TOKEN": adhocToken}},
	}
}

func (r *leaseRig) adhoc(ref string) string {
	r.t.Helper()
	v, err := r.svc.CreateLease(r.ctx, adhocOwner, adhocInput(ref))
	if err != nil {
		r.t.Fatalf("create ADHOC lease: %v", err)
	}
	return v.ID
}

func (r *leaseRig) claim(id string) targets.ClaimedLeaseView {
	r.t.Helper()
	v, err := r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: adhocClaimant, Host: "laptop"})
	if err != nil {
		r.t.Fatalf("claim: %v", err)
	}
	return v
}

func (r *leaseRig) report(id, state string) targets.LeaseView {
	r.t.Helper()
	v, err := r.svc.ReportLease(r.ctx, id, adhocHolder, targets.ReportInput{Claimant: adhocClaimant, State: state})
	if err != nil {
		r.t.Fatalf("report %s: %v", state, err)
	}
	return v
}

func TestAdhocCreateChecksWhatALeaseNames(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	target := r.target("lab", 0)
	for name, change := range map[string]func(*targets.CreateLeaseInput){
		"no holder":           func(in *targets.CreateLeaseInput) { in.Holder = nil },
		"a blank holder":      func(in *targets.CreateLeaseInput) { in.Holder = leasePtr(" ") },
		"a padded holder":     func(in *targets.CreateLeaseInput) { in.Holder = leasePtr(" a") },
		"a long holder":       func(in *targets.CreateLeaseInput) { in.Holder = leasePtr(strings.Repeat("x", 256)) },
		"a control character": func(in *targets.CreateLeaseInput) { in.Holder = leasePtr("a\x00b") },
		"release memory":      func(in *targets.CreateLeaseInput) { in.ReleaseMemory = leasePtr(100) },
		"a repository": func(in *targets.CreateLeaseInput) {
			in.Repository = &targets.RepositoryInput{ProjectID: "p", Name: "r"}
		},
		"an image build":                func(in *targets.CreateLeaseInput) { in.ImageBuild = map[string]any{"target": "x"} },
		"a pin":                         func(in *targets.CreateLeaseInput) { in.PinTargetID = &target },
		"a target to avoid":             func(in *targets.CreateLeaseInput) { in.AvoidTargetID = &target },
		"an adopted container":          func(in *targets.CreateLeaseInput) { in.Adopt = map[string]string{"container": "c", "volume": "v"} },
		"a capability":                  func(in *targets.CreateLeaseInput) { in.Requires = []string{"kvm"} },
		"a foreign image":               func(in *targets.CreateLeaseInput) { in.Spec["image"] = "evil/image:1" },
		"a holder of a WORKSPACE lease": func(in *targets.CreateLeaseInput) { in.SlotType = "WORKSPACE" },
	} {
		in := adhocInput("1")
		change(&in)
		if _, err := r.svc.CreateLease(r.ctx, adhocOwner, in); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			leaseWant(t, err, 400, "")
		}
	}

	v, err := r.svc.CreateLease(r.ctx, adhocOwner, adhocInput("1"))
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "QUEUED" || v.TargetID != nil || string(v.Spec) != "null" || v.Host != nil || v.Holder == nil || *v.Holder != adhocHolder {
		t.Fatalf("created = %+v", v)
	}
	_, err = r.svc.CreateLease(r.ctx, adhocOwner, adhocInput("1"))
	leaseWant(t, err, 409, syserr.LeaseExists)
}

// A free, signed-in target gets no ADHOC lease, and nothing that counts leases sees it.
func TestAdhocLeaseIsNoTargets(t *testing.T) {
	r := leaseNewRig(t, func(c *config.Config) {
		c.Targets.WarmImagePackages = map[string][]string{"qits/workspace": {"WORKSPACE", "ADHOC"}}
	}, nil)
	target := r.target("lab", 8000)
	r.exec("update target set login_claude='PRESENT' where id=$1", target)
	r.connect(target)
	queued, claimed, running := r.adhoc("1"), r.adhoc("2"), r.adhoc("3")
	r.claim(claimed)
	r.claim(running)
	r.report(running, "RUNNING")
	r.svc.Pass(r.ctx)

	for id, want := range map[string]string{queued: "QUEUED", claimed: "GRANTED", running: "RUNNING"} {
		if l := r.leaseRow(id); l.State != want || l.TargetID != nil || l.Detail != nil {
			t.Errorf("lease = %s on %v (%v), want %s on none", l.State, l.TargetID, l.Detail, want)
		}
	}
	u, err := r.svc.TargetsUsage(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u.UnplacedQueued != 0 || u.Targets[0].Leases.Running != 0 || u.Targets[0].Leases.Queued != 0 {
		t.Errorf("usage counts them: unplaced %d, leases %+v", u.UnplacedQueued, u.Targets[0].Leases)
	}
	for _, st := range []targets.SlotType{apigen.SlotTypeWorkspace.String(), apigen.SlotTypeAdhoc.String()} {
		c, err := r.svc.Capacity(r.ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		if c.Held != 0 || c.Queued != 0 || (st == apigen.SlotTypeAdhoc.String()) != (c.Grantable == 0) {
			t.Errorf("%s capacity = %+v", st, c)
		}
	}
	if got := r.svc.WarmSlotsOf("qits/workspace"); len(got) != 1 || got[0] != apigen.SlotTypeWorkspace.String() {
		t.Errorf("warm slots = %v, want WORKSPACE alone", got)
	}
	// A WORKSPACE lease of the same work still gets a slot.
	ws := r.lease("WORKSPACE", adhocOwner, "ws", leasePtr("ws-1"), nil, "QUEUED")
	r.svc.Pass(r.ctx)
	if l := r.leaseRow(ws); l.TargetID == nil || *l.TargetID != target {
		t.Errorf("the WORKSPACE lease is on %v (%v), want the target", l.TargetID, l.Detail)
	}
}

func TestAdhocSlotTypeCountsNothing(t *testing.T) {
	st, ok := targets.ParseSlotType(" adhoc ")
	if !ok || st != apigen.SlotTypeAdhoc.String() || targets.CountsSlots(st) || targets.UsesReleaseMemory(st) || targets.NeedsSignIn(st) || targets.OnTarget(st) {
		t.Fatalf("ADHOC = %v %v", st, ok)
	}
	for _, s := range targets.AllSlotTypes {
		if !targets.OnTarget(s) || targets.CountsSlots(s) == targets.UsesReleaseMemory(s) {
			t.Errorf("%s takes a slot %t and release memory %t", s, targets.CountsSlots(s), targets.UsesReleaseMemory(s))
		}
	}
	used := map[targets.SlotType]int{apigen.SlotTypeAdhoc.String(): 9, apigen.SlotTypeWorkspace.String(): 1}
	if n := (targets.TargetSlots{Total: 4, Used: used}).UsedTotal(); n != 1 {
		t.Errorf("used = %d, want 1", n)
	}
	if targets.CanEverRun(4, nil, nil, apigen.SlotTypeAdhoc.String()) {
		t.Error("a target can run an ADHOC lease")
	}
}

func TestAdhocClaim(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	r.outbox.reset()
	mine := targets.ClaimInput{Claimant: adhocClaimant, Host: "laptop"}

	for _, in := range []targets.ClaimInput{{Host: "h"}, {Claimant: "c"}, {Claimant: "c", Host: "a\nb"}, {Claimant: strings.Repeat("c", 256), Host: "h"}} {
		_, err := r.svc.ClaimLease(r.ctx, id, adhocHolder, in)
		leaseWant(t, err, 400, "")
	}
	for _, who := range []string{"", "someone-else"} {
		_, err := r.svc.ClaimLease(r.ctx, id, who, mine)
		leaseWant(t, err, 403, syserr.NotYourLease)
	}
	for _, none := range []string{"nope", "00000000-0000-4000-8000-00000000dead"} {
		_, err := r.svc.ClaimLease(r.ctx, none, adhocHolder, mine)
		leaseWant(t, err, 404, syserr.NoSuchLease)
	}
	ws := r.lease("WORKSPACE", adhocOwner, "ws", nil, nil, "QUEUED")
	_, err := r.svc.ClaimLease(r.ctx, ws, adhocHolder, mine)
	leaseWant(t, err, 409, syserr.NotAnAdhocLease)

	first := r.claim(id)
	if first.Lease.State != "GRANTED" || first.Lease.GrantedAt == nil || *first.Lease.Host != "laptop" || string(first.Lease.Spec) != "null" {
		t.Fatalf("claimed = %+v", first.Lease)
	}
	if first.Spec.Image != adhocImage || first.Spec.Env["QITS_TOKEN"] != adhocToken {
		t.Fatalf("spec = %+v", first.Spec)
	}
	again := r.claim(id)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(again)
	if !bytes.Equal(a, b) {
		t.Errorf("a repeated claim answers\n%s\nnot\n%s", b, a)
	}
	if n := len(r.outbox.named("TargetLeaseChanged")); n != 1 {
		t.Errorf("%d events, want 1 for the claim and none for its repeat", n)
	}
	_, err = r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: "other", Host: "desktop"})
	leaseWant(t, err, 409, syserr.LeaseClaimed)

	// The state of a running lease stays; a renamed machine is told on.
	r.report(id, "RUNNING")
	renamed, err := r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: adhocClaimant, Host: "new-name"})
	if err != nil || renamed.Lease.State != "RUNNING" || *renamed.Lease.Host != "new-name" {
		t.Errorf("claimed again while RUNNING = %+v (%v)", renamed.Lease, err)
	}
	if evs := r.outbox.named("TargetLeaseChanged"); evs[len(evs)-1].payload["host"] != "new-name" || evs[len(evs)-1].payload["holder"] != adhocHolder {
		t.Errorf("last event = %v", evs[len(evs)-1].payload)
	}

	r.report(id, "EXITED")
	_, err = r.svc.ClaimLease(r.ctx, id, adhocHolder, mine)
	leaseWant(t, err, 409, syserr.LeaseNotRunning)
}

func TestAdhocReport(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	say := func(in targets.ReportInput) (targets.LeaseView, error) {
		return r.svc.ReportLease(r.ctx, id, adhocHolder, in)
	}
	_, err := say(targets.ReportInput{Claimant: adhocClaimant, State: "RUNNING"})
	leaseWant(t, err, 409, syserr.LeaseNotClaimed)
	r.claim(id)
	r.outbox.reset()

	for _, in := range []targets.ReportInput{
		{State: "RUNNING"}, {Claimant: adhocClaimant}, {Claimant: adhocClaimant, State: "GRANTED"},
		{Claimant: adhocClaimant, State: "EXITED", ExitCode: leasePtr(1 << 40)},
	} {
		_, err := say(in)
		leaseWant(t, err, 400, "")
	}
	_, err = say(targets.ReportInput{Claimant: "other", State: "RUNNING"})
	leaseWant(t, err, 409, syserr.LeaseClaimed)
	_, err = r.svc.ReportLease(r.ctx, id, "someone-else", targets.ReportInput{Claimant: adhocClaimant, State: "RUNNING"})
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.ReportLease(r.ctx, "nope", adhocHolder, targets.ReportInput{Claimant: adhocClaimant, State: "RUNNING"})
	leaseWant(t, err, 404, syserr.NoSuchLease)

	r.exec("update lease set last_report_at = now() - interval '5 minutes' where id=$1", id)
	v, err := say(targets.ReportInput{Claimant: adhocClaimant, State: " running "})
	if err != nil || v.State != "RUNNING" || v.StartedAt == nil {
		t.Fatalf("RUNNING = %+v (%v)", v, err)
	}
	if at := r.leaseRow(id).LastReportAt; time.Since(*at) > time.Minute {
		t.Errorf("last report at %s, want now", at)
	}
	started := *v.StartedAt
	if v = r.report(id, "RUNNING"); !v.StartedAt.Equal(started) {
		t.Error("a keepalive moved startedAt")
	}
	if n := len(r.outbox.named("TargetLeaseChanged")); n != 1 {
		t.Errorf("%d events, want 1: a keepalive publishes nothing", n)
	}

	v, err = say(targets.ReportInput{Claimant: adhocClaimant, State: "EXITED", ExitCode: leasePtr(3), Detail: leasePtr(strings.Repeat("é", 2500) + "\x00")})
	if err != nil || v.State != "EXITED" || *v.ExitCode != 3 || len([]rune(*v.Detail)) != 2000 || v.EndedAt == nil {
		t.Fatalf("EXITED = %+v (%v)", v, err)
	}
	if v = r.report(id, "RUNNING"); v.State != "EXITED" {
		t.Errorf("RUNNING after EXITED = %s", v.State)
	}
	// The owner ends it, as it ends any exited lease; the CLI learns so.
	if v, err = r.svc.EndLeaseByOwner(r.ctx, id, adhocOwner, "done"); err != nil || v.State != "ENDED" {
		t.Fatalf("end = %+v (%v)", v, err)
	}
	_, err = say(targets.ReportInput{Claimant: adhocClaimant, State: "RUNNING"})
	leaseWant(t, err, 410, syserr.LeaseEnded)
	if !strings.Contains(err.Error(), "done") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	_, err = r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: "x", Host: "y"})
	leaseWant(t, err, 410, syserr.LeaseEnded)

	for state, want := range map[string][2]string{
		"FAILED": {"FAILED", "its holder's machine could not start it"},
		"ENDED":  {"EXITED", "its holder's machine removed its container"},
	} {
		other := r.adhoc(state)
		r.claim(other)
		if v := r.report(other, state); v.State != want[0] || *v.Detail != want[1] {
			t.Errorf("%s = %s (%s), want %v", state, v.State, *v.Detail, want)
		}
	}
}

func TestAdhocEnd(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	unclaimed := r.adhoc("0")
	if v, err := r.svc.EndLeaseByOwner(r.ctx, unclaimed, adhocOwner, ""); err != nil || v.State != "ENDED" {
		t.Fatalf("an unclaimed lease ends = %+v (%v)", v, err)
	}
	for i, last := range []string{"ENDED", "EXITED", "FAILED"} {
		id := r.adhoc(last)
		r.claim(id)
		if i > 0 {
			r.report(id, "RUNNING")
		}
		if v, err := r.svc.EndLeaseByOwner(r.ctx, id, adhocOwner, "deleted"); err != nil || v.State != "ENDING" {
			t.Fatalf("a claimed lease ends = %+v (%v)", v, err)
		}
		_, err := r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: adhocClaimant, Host: "laptop"})
		leaseWant(t, err, 409, syserr.LeaseEnding)
		if v := r.report(id, "RUNNING"); v.State != "ENDING" {
			t.Errorf("RUNNING while ENDING = %s", v.State)
		}
		if v := r.report(id, last); v.State != "ENDED" || *v.Detail != "deleted" {
			t.Errorf("%s while ENDING = %s (%s)", last, v.State, *v.Detail)
		}
	}
	// An operator's second end forces it, as for any lease.
	id := r.adhoc("op")
	r.claim(id)
	op := targets.Operator{Actor: "alice", Roles: "qits:admin"}
	if v, err := r.svc.EndLeaseByOperator(r.ctx, id, op, ""); err != nil || v.State != "ENDING" {
		t.Fatalf("operator end = %+v (%v)", v, err)
	}
	if v, err := r.svc.EndLeaseByOperator(r.ctx, id, op, ""); err != nil || v.State != "ENDED" {
		t.Fatalf("second operator end = %+v (%v)", v, err)
	}
}

// Only the grace time ends an ADHOC lease; every other sweep leaves it alone.
func TestAdhocSweeps(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	target := r.target("lab", 8000)
	r.connect(target)
	r.drop(target)
	old := time.Now().UTC().Add(-48 * time.Hour)

	queued := r.adhoc("queued")
	granted, running, ending, exited := r.adhoc("granted"), r.adhoc("running"), r.adhoc("ending"), r.adhoc("exited")
	for _, id := range []string{granted, running, ending, exited} {
		r.claim(id)
	}
	r.report(running, "RUNNING")
	r.report(exited, "EXITED")
	if _, err := r.svc.EndLeaseByOwner(r.ctx, ending, adhocOwner, "deleted"); err != nil {
		t.Fatal(err)
	}
	// Everything is two days old but the reports, and the work key is one a target's volume has.
	r.exec("update lease set requested_at=$1, granted_at=$1, claimed_at=case when claimant is null then null else $1::timestamptz end, ending_since=$1, work_key='rel-lost-'||owner_ref", old)
	r.exec("update target set last_seen_at=$1", old)
	r.exec(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at)
		select owner_app, work_key, $1, 'v-'||owner_ref, $2 from lease`, target, old)
	now := time.Now().UTC()
	r.outbox.reset()
	lost := 0
	for range 2 {
		r.svc.EndingDeadlineTick(r.ctx, now.Add(9*time.Minute))
		lost += len(r.svc.OfflineTargetsTick(r.ctx, now.Add(100*time.Hour)).Lost)
		r.svc.Pass(r.ctx)
	}
	if lost != 5 {
		t.Fatalf("the offline sweep lost %d volumes, want all 5: it proves nothing", lost)
	}
	for id, want := range map[string]string{queued: "QUEUED", granted: "GRANTED", running: "RUNNING", ending: "ENDING", exited: "EXITED"} {
		if l := r.leaseRow(id); l.State != want || l.TargetID != nil {
			t.Errorf("after the sweeps a %s lease is %s: %v", want, l.State, l.Detail)
		}
	}
	if n := len(r.outbox.named("TargetLeaseChanged")); n != 0 {
		t.Errorf("%d events", n)
	}

	r.svc.EndingDeadlineTick(r.ctx, now.Add(10*time.Minute+time.Second))
	for id, want := range map[string]string{
		queued: "", exited: "",
		granted: "no report from laptop for 10m0s", running: "no report from laptop for 10m0s",
		ending: "deleted; no report from laptop for 10m0s",
	} {
		l := r.leaseRow(id)
		if want == "" {
			if l.State == "ENDED" {
				t.Errorf("the grace time ended a lease nobody reports on: %v", l.Detail)
			}
			continue
		}
		if l.State != "ENDED" || l.EndedAt == nil || *l.Detail != want {
			t.Errorf("past the grace time = %s (%v), want ENDED (%s)", l.State, l.Detail, want)
		}
	}
	if n := len(r.outbox.named("TargetLeaseChanged")); n != 3 {
		t.Errorf("%d events, want 3", n)
	}
	_, err := r.svc.ReportLease(r.ctx, running, adhocHolder, targets.ReportInput{Claimant: adhocClaimant, State: "RUNNING"})
	leaseWant(t, err, 410, syserr.LeaseEnded)
}

func TestAdhocWorkKeyHoldsNoVolume(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	target := r.target("lab", 0)
	r.exec(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at, lost_at) values ($1, 'ws-1', $2, 'v', now(), now())`, adhocOwner, target)
	id := r.adhoc("1") // a lost volume on a target does not matter to it
	r.claim(id)
	if _, _, err := r.svc.PurgeWorkVolume(r.ctx, adhocOwner, "ws-1", false); err != nil {
		t.Errorf("the ADHOC lease keeps the volume: %v", err)
	}
}

func TestAdhocRefusesWhatNeedsARunner(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	spec := map[string]any{"image": adhocImage, "env": map[string]any{"QITS_TOKEN": "renewed"}}
	if _, err := r.svc.ReplaceLeaseSpec(r.ctx, id, adhocOwner, spec); err != nil {
		t.Fatalf("a new spec before the claim: %v", err)
	}
	if got := r.claim(id); got.Spec.Env["QITS_TOKEN"] != "renewed" {
		t.Errorf("the claim answers the old spec")
	}
	r.report(id, "RUNNING")
	exec := "00000000-0000-4000-8000-00000000beef"
	op := targets.Operator{Actor: "alice"}
	for name, call := range map[string]func() error{
		"refresh":          func() error { _, err := r.svc.RefreshLeaseByOwner(r.ctx, id, adhocOwner); return err },
		"operator refresh": func() error { _, err := r.svc.RefreshLeaseByOperator(r.ctx, id, op); return err },
		"list":             func() error { _, err := r.svc.ListLeaseExecs(r.ctx, id, nil); return err },
		"get":              func() error { _, err := r.svc.GetLeaseExecView(r.ctx, id, exec); return err },
		"log":              func() error { _, err := r.svc.ReadLeaseExecLog(r.ctx, id, exec, adhocOwner, false, 0); return err },
		"cancel":           func() error { _, err := r.svc.CancelLeaseExec(r.ctx, id, exec, adhocOwner, false); return err },
		"start": func() error {
			_, _, err := r.svc.StartLeaseExec(r.ctx, id, adhocOwner, false, targets.StartExecInput{Argv: []string{"true"}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { leaseWant(t, call(), 409, syserr.LeaseIsAdhoc) })
	}
	_, err := r.svc.ReplaceLeaseSpec(r.ctx, id, adhocOwner, spec)
	leaseWant(t, err, 409, syserr.LeaseClaimed)
	_, err = r.svc.ResizeLease(r.ctx, id, adhocOwner, leasePtr(5))
	leaseWant(t, err, 409, syserr.NotAReleaseLease)
	_, err = r.svc.ReprioritizeLease(r.ctx, id, adhocOwner, leasePtr(5))
	leaseWant(t, err, 409, syserr.NotAReleaseLease)
}

// The spec carries the workspace's token and the claimant proves an installation: neither leaves
// this service but in the holder's own claim.
func TestAdhocSecretsStayInside(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	r.claim(id)
	_, _ = r.svc.ClaimLease(r.ctx, id, adhocHolder, targets.ClaimInput{Claimant: "other", Host: "h"})
	r.report(id, "RUNNING")
	one, err := r.svc.GetLeaseView(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	all, err := r.svc.ListLeases(r.ctx, targets.LeaseFilter{})
	if err != nil {
		t.Fatal(err)
	}
	r.svc.EndingDeadlineTick(r.ctx, time.Now().UTC().Add(time.Hour))
	if !strings.Contains(logs.String(), id) {
		t.Error("the claim is not logged")
	}
	seen, _ := json.Marshal([]any{one, all, r.audit(nil)})
	text := string(seen) + logs.String()
	for _, e := range r.outbox.named("TargetLeaseChanged") {
		raw, _ := json.Marshal(e.payload)
		text += string(raw)
	}
	for _, secret := range []string{adhocToken, adhocClaimant, "QITS_TOKEN", adhocImage} {
		if strings.Contains(text, secret) {
			t.Errorf("%s is shown", secret)
		}
	}
}

func TestAnOutageOfThisServiceEndsNoAdhocLease(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	id := r.adhoc("1")
	r.claim(id)
	r.report(id, "RUNNING")
	// The last report is from before the outage, and this service started a moment ago.
	r.exec("update lease set last_report_at = last_report_at - interval '1 hour' where id = $1", id)
	r.svc.EndingDeadlineTick(r.ctx, time.Now().UTC().Add(9*time.Minute))
	if l := r.leaseRow(id); l.State != "RUNNING" {
		t.Errorf("after an outage = %s (%v)", l.State, l.Detail)
	}
	r.svc.EndingDeadlineTick(r.ctx, time.Now().UTC().Add(11*time.Minute))
	if l := r.leaseRow(id); l.State != "ENDED" {
		t.Errorf("still no report = %s", l.State)
	}
}
