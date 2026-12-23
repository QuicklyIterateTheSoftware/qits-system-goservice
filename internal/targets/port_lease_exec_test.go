package targets_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// Commands in a running lease, ported from the retired Java ReleaseExecTest and ReleaseStepsTest
// (the step log page).

type leaseExecFixture struct {
	r     *leaseRig
	lab   string
	lease string
	s     *leaseSender
}

func leaseRunningRelease(t *testing.T) *leaseExecFixture {
	t.Helper()
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	wk := "rel-rr-1"
	id := r.lease("RELEASE", leaseRelease, "rel-rr-1-step", &wk, &lab, "RUNNING")
	return &leaseExecFixture{r: r, lab: lab, lease: id}
}

func leaseOK(execs ...protocol.ExecReport) *protocol.ExecResult {
	return &protocol.ExecResult{Status: "OK", Execs: execs}
}

// answering answers each exec op with what byOp names for it (nil: no answer).
func leaseAnswering(byOp map[string]func(frame map[string]any) *protocol.ExecResult) func(map[string]any) *protocol.ExecResult {
	return func(frame map[string]any) *protocol.ExecResult {
		if fn := byOp[frame["op"].(string)]; fn != nil {
			return fn(frame)
		}
		return nil
	}
}

// aCommandStartsWithItsEnvironmentOnTheWireOnlyAndReadsBackWithoutIt.
func TestLeaseACommandStartsWithItsEnvironmentOnTheWireOnly(t *testing.T) {
	f := leaseRunningRelease(t)
	f.s = f.r.connect(f.lab)
	f.s.answer(func(map[string]any) *protocol.ExecResult { return leaseOK() })
	v, started, err := f.r.svc.StartLeaseExec(f.r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{
		Script: "mvn verify", Env: map[string]string{"MAVEN_OPTS": "-Xmx1g"}, Workdir: leasePtr("/workspace/app"),
	})
	if err != nil || !started {
		t.Fatalf("start = %v, %v", started, err)
	}
	frame := f.s.last(protocol.TypeExec)
	argv := frame["argv"].([]string)
	if frame["op"] != "START" || frame["leaseId"] != f.lease || *frame["workVolume"].(*string) != "rel-rr-1" ||
		frame["env"].(map[string]string)["MAVEN_OPTS"] != "-Xmx1g" || argv[0] != "/bin/sh" || argv[4] != "mvn verify" {
		t.Fatalf("start frame = %v", frame)
	}
	if !slices.Equal(v.EnvKeys, []string{"MAVEN_OPTS"}) || v.Argv[3] != "qits-step" || *v.WorkKey != "rel-rr-1" || v.StartedAt == nil || v.State.String() != "RUNNING" {
		t.Fatalf("started = %+v", v)
	}
	row := f.r.execRow(v.ID)
	if strings.Contains(string(row.EnvKeys), "Xmx") || row.SecretEnv {
		t.Fatalf("stored = %s secret %v", row.EnvKeys, row.SecretEnv)
	}

	// aRequestsOwnLeaseTakesASecret: a secret-looking key marks the command secret.
	sec, _, err := f.r.svc.StartLeaseExec(f.r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{
		Argv: []string{"true"}, Env: map[string]string{"QITS_TOKEN": "t"},
	})
	if err != nil || !f.r.execRow(sec.ID).SecretEnv {
		t.Fatalf("secret start = %v", err)
	}
	if se := f.s.last(protocol.TypeExec)["secretEnv"].(*bool); !*se {
		t.Fatal("the start frame of a secret command does not say so")
	}
}

// onlyTheOwnerStartsAndOnlyInARunningReleaseLease / aMalformedStartIsRefusedBeforeAnythingIsWritten.
func TestLeaseOnlyTheOwnerStartsAndOnlyInARunningLease(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	_, _, err := r.svc.StartLeaseExec(r.ctx, f.lease, "qits-ci", false, targets.StartExecInput{Argv: []string{"true"}})
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, _, err = r.svc.StartLeaseExec(r.ctx, "00000000-0000-4000-8000-000000000999", leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}})
	leaseWant(t, err, 404, "")
	queued := r.lease("RELEASE", leaseRelease, "q-1", leasePtr("rel-rr-q"), nil, "QUEUED")
	_, _, err = r.svc.StartLeaseExec(r.ctx, queued, leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}})
	leaseWant(t, err, 409, syserr.LeaseNotRunning)
	for _, in := range []targets.StartExecInput{{}, {Script: "  "}, {Argv: []string{}}} {
		_, _, err = r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, true, in)
		leaseWant(t, err, 400, "")
	}
	if rows, _ := r.svc.ListLeaseExecs(r.ctx, f.lease, nil); len(rows) != 0 {
		t.Fatalf("refused starts stored %d commands", len(rows))
	}
}

// aRunnerThatIsNotConnectedOrRefusesLeavesAFailedCommand; aStartWithAKeyItsLeaseHoldsAnswersThatCommand.
func TestLeaseAStartTheRunnerRefusesLeavesAFailedCommandAndGivesItsKeyUp(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	key := "build.1"
	_, _, err := r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}, Key: &key})
	leaseWant(t, err, 409, syserr.TargetOffline)

	f.s = r.connect(f.lab)
	f.s.answer(func(map[string]any) *protocol.ExecResult {
		return &protocol.ExecResult{Status: "REFUSED", Detail: leasePtr("no such user")}
	})
	_, _, err = r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}})
	// The openapi's 409 with the runner's own words, by which qits-release waits (qits-4386).
	leaseWant(t, err, 409, syserr.ExecRefused)
	if !strings.Contains(err.Error(), "no such user") {
		t.Fatalf("the refusal does not say why: %v", err)
	}
	f.s.answer(func(map[string]any) *protocol.ExecResult { return &protocol.ExecResult{Status: "FAILED"} })
	_, _, err = r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}})
	leaseWant(t, err, 502, syserr.ExecFailed)

	rows, err := r.svc.ListLeaseExecs(r.ctx, f.lease, nil)
	if err != nil || len(rows) != 3 {
		t.Fatalf("commands = %d, %v", len(rows), err)
	}
	for _, e := range rows {
		if e.State.String() != "FAILED" || e.EndedAt == nil || e.Key != nil {
			t.Fatalf("failed start = %+v", e)
		}
	}

	// The key given up is taken by the next start, and a repeat answers that command.
	f.s.answer(func(map[string]any) *protocol.ExecResult { return leaseOK() })
	first, started, err := r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{Argv: []string{"true"}, Key: &key})
	if err != nil || !started {
		t.Fatalf("keyed start = %v, %v", started, err)
	}
	starts := len(f.s.typed(protocol.TypeExec))
	again, started, err := r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, false, targets.StartExecInput{Argv: []string{"other"}, Key: &key})
	if err != nil || started || again.ID != first.ID || len(f.s.typed(protocol.TypeExec)) != starts {
		t.Fatalf("repeat = %+v %v, %v", again, started, err)
	}
	// aListingWithAKeyAnswersOnlyTheCommandThatHoldsIt.
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": func(map[string]any) *protocol.ExecResult {
			return leaseOK(protocol.ExecReport{ExecID: first.ID, State: "RUNNING"})
		},
	}))
	keyed, err := r.svc.ListLeaseExecs(r.ctx, f.lease, leasePtr(" build.1 "))
	if err != nil || len(keyed) != 1 || keyed[0].ID != first.ID {
		t.Fatalf("keyed listing = %+v, %v", keyed, err)
	}
	_, err = r.svc.ListLeaseExecs(r.ctx, "00000000-0000-4000-8000-000000000999", nil)
	leaseWant(t, err, 404, "")
}

// A start the runner never answers fails (in the Go port) with 504 EXEC_TIMEOUT.
// aStartTheRunnerNeverAnswersIsA504AndReadsAsRunning (qits-4298 regression: the Go port recorded
// such a command FAILED and gave its key up, so the runner's own report of it was dropped and a
// retry under the same key started it a second time).
func TestLeaseAStartTheRunnerNeverAnswersIsA504AndReadsAsRunning(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	key := "build.1"
	_, _, err := r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, true, targets.StartExecInput{Argv: []string{"true"}, Key: &key})
	leaseWant(t, err, 504, syserr.ExecTimeout)
	if !strings.Contains(err.Error(), "may run") {
		t.Fatalf("the timeout does not say the command may run: %v", err)
	}
	rows, _ := r.q.ListLeaseExecs(r.ctx, f.lease)
	if len(rows) != 1 || rows[0].State != "RUNNING" || rows[0].StartedAt == nil || rows[0].EndedAt != nil ||
		rows[0].StartKey == nil || *rows[0].StartKey != key {
		t.Fatalf("the unanswered start = %+v", rows)
	}
	id := rows[0].ID

	// A retry under the same key answers that command and starts nothing.
	starts := len(f.s.typed(protocol.TypeExec))
	again, started, err := r.svc.StartLeaseExec(r.ctx, f.lease, leaseRelease, true, targets.StartExecInput{Argv: []string{"true"}, Key: &key})
	if err != nil || started || again.ID != id || len(f.s.typed(protocol.TypeExec)) != starts {
		t.Fatalf("the retry = %+v started=%v %v (frames %d -> %d)", again, started, err, starts, len(f.s.typed(protocol.TypeExec)))
	}

	// The runner's own report of the command settles it with its real exit code.
	r.svc.OnExecExited(r.ctx, f.lab, protocol.ExecExited{LeaseID: f.lease, Report: protocol.ExecReport{
		ExecID: id, State: "EXITED", ExitCode: leasePtr(3),
	}})
	if e := r.execRow(id); e.State != "EXITED" || e.ExitCode == nil || *e.ExitCode != 3 {
		t.Fatalf("after the runner's report = %+v", e)
	}
}

// readsRefreshFromTheRunnerAndAMissingCommandFails / aRunnerThatDoesNotAnswerTheStatesChangesNothing.
func TestLeaseReadsRefreshFromTheRunnerAndAMissingCommandFails(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	a := r.runningExec(f.lease, true, time.Minute)
	b := r.runningExec(f.lease, true, time.Minute)
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": func(frame map[string]any) *protocol.ExecResult {
			got := slices.Sorted(slices.Values(frame["execIds"].([]string)))
			if !slices.Equal(got, slices.Sorted(slices.Values([]string{a, b}))) {
				t.Errorf("STATES asked for %v", got)
			}
			return leaseOK(protocol.ExecReport{ExecID: a, State: "EXITED", ExitCode: leasePtr(137), OomKilled: leasePtr(true)})
		},
	}))
	rows, err := r.svc.ListLeaseExecs(r.ctx, f.lease, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("list = %d, %v", len(rows), err)
	}
	for _, e := range rows {
		switch e.ID {
		case a:
			if e.State.String() != "EXITED" || *e.ExitCode != 137 || !*e.OomKilled {
				t.Fatalf("a = %+v", e)
			}
		case b:
			if e.State.String() != "FAILED" || !strings.Contains(*e.Detail, "no longer has it") {
				t.Fatalf("b = %+v", e)
			}
		}
	}
	if n := len(r.outbox.named("TargetExecChanged")); n != 2 {
		t.Fatalf("TargetExecChanged = %d, want 2", n)
	}
	// Nothing runs any more: a read asks the runner nothing.
	asked := len(f.s.typed(protocol.TypeExec))
	if v, err := r.svc.GetLeaseExecView(r.ctx, f.lease, a); err != nil || v.State.String() != "EXITED" || len(f.s.typed(protocol.TypeExec)) != asked {
		t.Fatalf("read = %+v, %v", v, err)
	}
	_, err = r.svc.GetLeaseExecView(r.ctx, f.lease, "00000000-0000-4000-8000-000000000999")
	leaseWant(t, err, 404, "")
	_, err = r.svc.GetLeaseExecView(r.ctx, f.lease, "not-a-uuid")
	leaseWant(t, err, 404, "")
	other := r.lease("RELEASE", leaseRelease, "rel-rr-2-step", leasePtr("rel-rr-2"), &f.lab, "RUNNING")
	_, err = r.svc.GetLeaseExecView(r.ctx, other, a)
	leaseWant(t, err, 404, "")

	// A runner that does not answer OK changes nothing.
	c := r.runningExec(f.lease, true, time.Minute)
	f.s.answer(func(map[string]any) *protocol.ExecResult {
		return &protocol.ExecResult{Status: "FAILED", Detail: leasePtr("docker died")}
	})
	if v, err := r.svc.GetLeaseExecView(r.ctx, f.lease, c); err != nil || v.State.String() != "RUNNING" {
		t.Fatalf("read with a failing runner = %+v, %v", v.State, err)
	}
	// A report without a state, or RUNNING, keeps it running.
	f.s.answer(func(map[string]any) *protocol.ExecResult { return leaseOK(protocol.ExecReport{ExecID: c}) })
	if v, _ := r.svc.GetLeaseExecView(r.ctx, f.lease, c); v.State.String() != "RUNNING" {
		t.Fatalf("read with a stateless report = %s", v.State)
	}
}

// qits-4857: a start confirmed while a read asks the runner about the other
// commands of the lease is not in that answer. It is not missing: the next read
// asks for it, and it is still running. A command the runner was asked about and
// did not name still fails.
func TestLeaseAStartConfirmedDuringARefreshIsNotMissing(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	other := r.runningExec(f.lease, true, time.Minute)
	fresh := r.runningExec(f.lease, false, 0)
	var asks [][]string
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": func(frame map[string]any) *protocol.ExecResult {
			got := slices.Sorted(slices.Values(frame["execIds"].([]string)))
			asks = append(asks, got)
			if len(asks) == 1 {
				// The start of fresh is confirmed while this answer is on its way.
				r.exec("update lease_exec set started_at=now() where id=$1", fresh)
				return leaseOK(protocol.ExecReport{ExecID: other, State: "RUNNING"})
			}
			return leaseOK(protocol.ExecReport{ExecID: other, State: "RUNNING"},
				protocol.ExecReport{ExecID: fresh, State: "RUNNING"})
		},
	}))
	if v, err := r.svc.GetLeaseExecView(r.ctx, f.lease, other); err != nil || v.State.String() != "RUNNING" {
		t.Fatalf("other = %+v, %v", v, err)
	}
	if !slices.Equal(asks[0], []string{other}) {
		t.Fatalf("the first read asked for %v", asks[0])
	}
	if e := r.execRow(fresh); e.State != "RUNNING" {
		t.Fatalf("a start confirmed during the read was settled %s: %v", e.State, e.Detail)
	}
	if n := len(r.outbox.named("TargetExecChanged")); n != 0 {
		t.Fatalf("TargetExecChanged = %d, want 0", n)
	}
	// The next read asks for it, and it survives.
	if v, err := r.svc.GetLeaseExecView(r.ctx, f.lease, fresh); err != nil || v.State.String() != "RUNNING" {
		t.Fatalf("fresh = %+v, %v", v, err)
	}
	if len(asks) != 2 || !slices.Contains(asks[1], fresh) {
		t.Fatalf("asks = %v", asks)
	}
	// Asked about and not named: really lost.
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": func(map[string]any) *protocol.ExecResult {
			return leaseOK(protocol.ExecReport{ExecID: other, State: "RUNNING"})
		},
	}))
	if v, _ := r.svc.GetLeaseExecView(r.ctx, f.lease, fresh); v.State.String() != "FAILED" || !strings.Contains(*v.Detail, "no longer has it") {
		t.Fatalf("a lost command = %+v", v)
	}
}

// aCommandOfALeaseThatStoppedRunningFails / anUnconfirmedStartFailsOnlyOnceItIsOld.
func TestLeaseACommandOfALeaseThatStoppedFailsAndAnUnconfirmedOneOnlyWhenOld(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	f.s.answer(func(map[string]any) *protocol.ExecResult { return leaseOK() })
	fresh := r.runningExec(f.lease, false, 0)
	old := r.runningExec(f.lease, false, 10*time.Minute)
	if _, err := r.svc.ListLeaseExecs(r.ctx, f.lease, nil); err != nil {
		t.Fatalf("list: %v", err)
	}
	if r.execRow(fresh).State != "RUNNING" || r.execRow(old).State != "FAILED" {
		t.Fatalf("fresh %s, old %s", r.execRow(fresh).State, r.execRow(old).State)
	}

	r.exec("update lease set state='EXITED' where id=$1", f.lease)
	rows, _ := r.svc.ListLeaseExecs(r.ctx, f.lease, nil)
	for _, e := range rows {
		if e.ID == fresh && (e.State.String() != "FAILED" || !strings.Contains(*e.Detail, "EXITED")) {
			t.Fatalf("a command of an exited lease = %+v", e)
		}
	}
	_, err := r.svc.ReadLeaseExecLog(r.ctx, f.lease, fresh, leaseRelease, false, 0)
	leaseWant(t, err, 409, syserr.LeaseNotRunning)
}

// aCancelReachesTheRunnerAndAnEndedCommandIsAnsweredAsItIs.
func TestLeaseACancelReachesTheRunnerAndAnEndedCommandIsAnsweredAsItIs(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	a := r.runningExec(f.lease, true, time.Minute)
	_, err := r.svc.CancelLeaseExec(r.ctx, f.lease, a, "qits-ci", false)
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.CancelLeaseExec(r.ctx, "00000000-0000-4000-8000-000000000999", a, leaseRelease, false)
	leaseWant(t, err, 404, "")
	_, err = r.svc.CancelLeaseExec(r.ctx, f.lease, "x", leaseRelease, false)
	leaseWant(t, err, 404, "")
	_, err = r.svc.CancelLeaseExec(r.ctx, f.lease, "00000000-0000-4000-8000-000000000999", leaseRelease, false)
	leaseWant(t, err, 404, "")

	stillRunning := func(frame map[string]any) *protocol.ExecResult {
		var reps []protocol.ExecReport
		for _, id := range frame["execIds"].([]string) {
			reps = append(reps, protocol.ExecReport{ExecID: id, State: "RUNNING"})
		}
		return leaseOK(reps...)
	}
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": stillRunning,
		"CANCEL": func(frame map[string]any) *protocol.ExecResult {
			if *frame["execId"].(*string) != a {
				t.Errorf("cancel of %v", frame["execId"])
			}
			return leaseOK(protocol.ExecReport{ExecID: a, State: "CANCELLED", ExitCode: leasePtr(143), OomKilled: leasePtr(false), Detail: leasePtr("killed")})
		},
	}))
	v, err := r.svc.CancelLeaseExec(r.ctx, f.lease, a, leaseRelease, false)
	if err != nil || v.State.String() != "CANCELLED" || *v.ExitCode != 143 || *v.Detail != "killed" || v.EndedAt == nil {
		t.Fatalf("cancel = %+v, %v", v, err)
	}
	if again, err := r.svc.CancelLeaseExec(r.ctx, f.lease, a, leaseRelease, true); err != nil || again.State.String() != "CANCELLED" {
		t.Fatalf("cancel again = %+v, %v", again, err)
	}
	if n := len(r.outbox.named("TargetExecChanged")); n != 1 {
		t.Fatalf("TargetExecChanged = %d, want 1", n)
	}
}

// qits-4298 regressions: the Go port recorded CANCELLED whatever the runner said, so a command
// that had already ended lost its exit code, and one the runner could not cancel, or would end
// later, read CANCELLED while its real end was dropped (only RUNNING rows are settled).
// aCancelReachesTheRunnerAndAnEndedCommandIsAnsweredAsItIs (its second half) in Java.
func TestLeaseACancelRecordsOnlyWhatTheRunnerReports(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	f.s = r.connect(f.lab)
	cancels := func() int {
		n := 0
		for _, fr := range f.s.typed(protocol.TypeExec) {
			if fr["op"] == "CANCEL" {
				n++
			}
		}
		return n
	}

	// Ended already: answered with its real end, and nothing is cancelled.
	done := r.runningExec(f.lease, true, time.Minute)
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": func(map[string]any) *protocol.ExecResult {
			return leaseOK(protocol.ExecReport{ExecID: done, State: "EXITED", ExitCode: leasePtr(0)})
		},
		"CANCEL": func(map[string]any) *protocol.ExecResult { return leaseOK() },
	}))
	if v, err := r.svc.CancelLeaseExec(r.ctx, f.lease, done, leaseRelease, false); err != nil || v.State.String() != "EXITED" || *v.ExitCode != 0 {
		t.Fatalf("cancel of an ended command = %+v, %v", v, err)
	}
	if n := cancels(); n != 0 {
		t.Fatalf("an ended command was cancelled %d times", n)
	}

	running := func(frame map[string]any) *protocol.ExecResult {
		var reps []protocol.ExecReport
		for _, id := range frame["execIds"].([]string) {
			reps = append(reps, protocol.ExecReport{ExecID: id, State: "RUNNING"})
		}
		return leaseOK(reps...)
	}
	// Accepted without a report: still RUNNING, and the runner's push of its end lands.
	b := r.runningExec(f.lease, true, time.Minute)
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": running,
		"CANCEL": func(map[string]any) *protocol.ExecResult { return leaseOK() },
	}))
	if v, err := r.svc.CancelLeaseExec(r.ctx, f.lease, b, leaseRelease, false); err != nil || v.State.String() != "RUNNING" {
		t.Fatalf("cancel without a report = %+v, %v", v, err)
	}
	r.svc.OnExecExited(r.ctx, f.lab, protocol.ExecExited{LeaseID: f.lease, Report: protocol.ExecReport{
		ExecID: b, State: "CANCELLED", ExitCode: leasePtr(143),
	}})
	if e := r.execRow(b); e.State != "CANCELLED" || e.ExitCode == nil || *e.ExitCode != 143 {
		t.Fatalf("after the runner's push = %+v", e)
	}

	// The runner does not know it: 404, and nothing is recorded.
	c := r.runningExec(f.lease, true, time.Minute)
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": running,
		"CANCEL": func(map[string]any) *protocol.ExecResult {
			return &protocol.ExecResult{Status: "NOT_FOUND", Detail: leasePtr("gone")}
		},
	}))
	_, err := r.svc.CancelLeaseExec(r.ctx, f.lease, c, leaseRelease, false)
	leaseWant(t, err, 404, syserr.NoSuchExec)
	// It cannot cancel it: 502.
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{
		"STATES": running,
		"CANCEL": func(map[string]any) *protocol.ExecResult {
			return &protocol.ExecResult{Status: "FAILED", Detail: leasePtr("docker died")}
		},
	}))
	_, err = r.svc.CancelLeaseExec(r.ctx, f.lease, c, leaseRelease, false)
	leaseWant(t, err, 502, syserr.ExecFailed)
	// It does not answer the cancel: 504, the command may still run.
	f.s.answer(leaseAnswering(map[string]func(map[string]any) *protocol.ExecResult{"STATES": running}))
	_, err = r.svc.CancelLeaseExec(r.ctx, f.lease, c, leaseRelease, false)
	leaseWant(t, err, 504, syserr.ExecTimeout)
	if e := r.execRow(c); e.State != "RUNNING" || e.EndedAt != nil {
		t.Fatalf("a cancel the runner did not carry out recorded %+v", e)
	}
	// Its runner gone: the command is not recorded cancelled either.
	r.drop(f.lab)
	if _, err := r.svc.CancelLeaseExec(r.ctx, f.lease, c, leaseRelease, false); err == nil {
		t.Fatal("a cancel with no runner passed")
	}
	if e := r.execRow(c); e.State != "RUNNING" {
		t.Fatalf("a cancel with no runner recorded %s", e.State)
	}
	if n := len(r.outbox.named("TargetExecChanged")); n != 2 {
		t.Fatalf("TargetExecChanged = %d, want 2 (the refresh's EXITED and the push's CANCELLED)", n)
	}
}

// theOwnerReadsTheStepLogPageByPage / anOperatorReadsAnyStepLog / aLogPageCarriesWhetherTheCommandHadASecret.
func TestLeaseTheOwnerReadsACommandsLogPageByPage(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	a := r.runningExec(f.lease, true, time.Minute)
	r.exec("update lease_exec set secret_env=true, exit_code=1 where id=$1", a)

	_, err := r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, "qits-ci", false, 0)
	leaseWant(t, err, 403, syserr.NotYourLease)
	_, err = r.svc.ReadLeaseExecLog(r.ctx, "00000000-0000-4000-8000-000000000999", a, leaseRelease, false, 0)
	leaseWant(t, err, 404, "")
	_, err = r.svc.ReadLeaseExecLog(r.ctx, f.lease, "x", leaseRelease, false, 0)
	leaseWant(t, err, 404, syserr.NoSuchExec)
	_, err = r.svc.ReadLeaseExecLog(r.ctx, f.lease, "00000000-0000-4000-8000-000000000999", leaseRelease, false, 0)
	leaseWant(t, err, 404, syserr.NoSuchExec)
	other := r.lease("RELEASE", leaseRelease, "rel-rr-2-step", leasePtr("rel-rr-2"), &f.lab, "RUNNING")
	_, err = r.svc.ReadLeaseExecLog(r.ctx, other, a, leaseRelease, false, 0)
	leaseWant(t, err, 404, syserr.NoSuchExec)

	// Not connected: 409 TARGET_UNAVAILABLE.
	_, err = r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, leaseRelease, false, 0)
	leaseWant(t, err, 409, syserr.TargetUnavailable)

	f.s = r.connect(f.lab)
	var asked []map[string]any
	answer := func(res *protocol.ExecResult) {
		f.s.answer(func(frame map[string]any) *protocol.ExecResult {
			asked = append(asked, frame)
			return res
		})
	}
	answer(&protocol.ExecResult{Status: "OK", Text: leasePtr("line ***\n"), Offset: leasePtr(int64(14)), More: true})
	page, err := r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, "", true, 5)
	if err != nil || page.Text != "line ***\n" || page.Cursor != 14 || !page.Truncated || page.ExecID != a {
		t.Fatalf("page = %+v, %v", page, err)
	}
	last := asked[len(asked)-1]
	if *last["offset"].(*int64) != 5 || !*last["secretEnv"].(*bool) || last["op"] != "LOG_PAGE" {
		t.Fatalf("log page frame = %v", last)
	}
	answer(&protocol.ExecResult{Status: "OK", Text: leasePtr("")})
	if page, err := r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, leaseRelease, false, 2); err != nil || page.Cursor != 2 || page.Truncated {
		t.Fatalf("empty page = %+v, %v", page, err)
	}

	refusals := []struct {
		res    protocol.ExecResult
		status int
		code   string
	}{
		{protocol.ExecResult{Status: "REFUSED", Detail: leasePtr("the log is withheld")}, 409, syserr.ExecLogWithheld},
		{protocol.ExecResult{Status: "REFUSED", Detail: leasePtr("other")}, 409, syserr.ExecRefused},
		{protocol.ExecResult{Status: "NOT_FOUND", Detail: leasePtr(targets.RunnerNoExec + a)}, 409, syserr.ExecLogGone},
		{protocol.ExecResult{Status: "NOT_FOUND"}, 409, syserr.TargetUnavailable},
		{protocol.ExecResult{Status: "FAILED", Detail: leasePtr("docker died")}, 502, syserr.DockerFailed},
	}
	for _, c := range refusals {
		res := c.res
		answer(&res)
		_, err := r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, leaseRelease, false, 0)
		leaseWant(t, err, c.status, c.code)
		if c.code == syserr.ExecLogGone && !strings.Contains(err.Error(), "exit code 1") {
			t.Fatalf("a gone log does not name the exit code: %v", err)
		}
	}
	// A runner that never answers: 504 DOCKER_TIMEOUT.
	answer(nil)
	_, err = r.svc.ReadLeaseExecLog(r.ctx, f.lease, a, leaseRelease, false, 0)
	leaseWant(t, err, 504, syserr.DockerTimeout)
}

// execExitedPushSettlesCommandImmediatelyWithoutPolling (ReleaseExecTest).
func TestLeaseAnExecExitedPushSettlesTheCommand(t *testing.T) {
	f := leaseRunningRelease(t)
	r := f.r
	a := r.runningExec(f.lease, true, time.Minute)
	r.svc.OnExecExited(r.ctx, f.lab, protocol.ExecExited{LeaseID: f.lease, Report: protocol.ExecReport{
		ExecID: a, State: "EXITED", ExitCode: leasePtr(0),
	}})
	e := r.execRow(a)
	if e.State != "EXITED" || e.EndedAt == nil || e.ExitCode == nil || *e.ExitCode != 0 {
		t.Fatalf("after exec-exited = %+v", e)
	}
	evs := r.outbox.named("TargetExecChanged")
	if len(evs) != 1 || evs[0].payload["state"] != "EXITED" {
		t.Fatalf("events = %+v", evs)
	}
	// A second push, or one for an unknown command, changes nothing.
	r.svc.OnExecExited(r.ctx, f.lab, protocol.ExecExited{LeaseID: f.lease, Report: protocol.ExecReport{ExecID: a, State: "FAILED"}})
	r.svc.OnExecExited(r.ctx, f.lab, protocol.ExecExited{LeaseID: f.lease, Report: protocol.ExecReport{ExecID: "00000000-0000-4000-8000-000000000999", State: "FAILED"}})
	if r.execRow(a).State != "EXITED" || len(r.outbox.named("TargetExecChanged")) != 1 {
		t.Fatal("a repeated push changed the command")
	}
}
