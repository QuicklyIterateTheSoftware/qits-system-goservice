package runner

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

func wantSysErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != status || se.Code != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
}

func TestManagersDefaultTheirTimeouts(t *testing.T) {
	if m := NewHealthManager(nil, 0); m.timeout != 45*time.Second {
		t.Errorf("health timeout = %s", m.timeout)
	}
	if m := NewDockerManager(nil, -1); m.timeout != 15*time.Second {
		t.Errorf("docker timeout = %s", m.timeout)
	}
	if m := NewExecManager(nil, 0); m.timeout != 60*time.Second {
		t.Errorf("exec timeout = %s", m.timeout)
	}
	// The runners give a sign-in 10 minutes from its start (Java: SignIns.DEADLINE, Go:
	// signin.Timing.SignInDeadline); their EXPIRED must come before the service lets go.
	const runnerDeadline = 10 * time.Minute
	if m := NewSignInManager(nil, 0); m.timeout <= runnerDeadline || m.timeout > runnerDeadline+time.Minute {
		t.Errorf("sign-in timeout = %s, want a little more than the runners' %s", m.timeout, runnerDeadline)
	}
}

func TestHealthCheckRPC(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewHealthManager(r, 50*time.Millisecond)

	_, err := m.Check(ctx, "t1")
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)

	s := portGreeted(r, "t1", "c", "c1", "v")
	// No answer: the check times out 504 RUNNER_TIMEOUT.
	_, err = m.Check(ctx, "t1")
	wantSysErr(t, err, http.StatusGatewayTimeout, syserr.RunnerTimeout)

	// The runner answers the request it was sent.
	s.onSend = func(f map[string]any) {
		go m.Complete(protocol.HealthReport{RequestID: f["requestId"].(string), OK: true})
	}
	rep, err := m.Check(ctx, "t1")
	if err != nil || !rep.OK {
		t.Fatalf("check = %+v, %v", rep, err)
	}
	if f := s.last(); f["type"] != protocol.TypeHealthCheck || f["requestId"] != rep.RequestID {
		t.Fatalf("frame = %v", f)
	}

	// A cancelled caller stops waiting.
	s.onSend = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Check(cctx, "t1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check err = %v", err)
	}
	// A report naming no pending request completes nothing.
	if m.Complete(protocol.HealthReport{}) || m.Complete(protocol.HealthReport{RequestID: "stray"}) {
		t.Fatal("a stray report completed a check")
	}
}

func TestDockerRPC(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewDockerManager(r, 50*time.Millisecond)

	_, err := m.Call(ctx, "t1", "PS", nil, nil, nil, nil, nil)
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)

	s := portGreeted(r, "t1", "c", "c1", "v")
	_, err = m.Call(ctx, "t1", "PS", nil, nil, nil, nil, nil)
	wantSysErr(t, err, http.StatusGatewayTimeout, syserr.DockerTimeout)

	body := "[]"
	s.onSend = func(f map[string]any) {
		go m.Complete(protocol.DockerResult{RequestID: f["requestId"].(string), Status: "OK", Body: &body})
	}
	name := "c"
	res, err := m.Call(ctx, "t1", "LOGS", &name, nil, nil, []string{"x"}, nil)
	if err != nil || res.Status != "OK" || *res.Body != "[]" {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if f := s.last(); f["op"] != "LOGS" || f["name"].(*string) != &name {
		t.Fatalf("frame = %v", f)
	}

	s.onSend = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Do(cctx, "t1", protocol.DockerRequest{Op: "PS"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call err = %v", err)
	}
	m.Complete(protocol.DockerResult{RequestID: "stray"}) // must not block or panic
}

func TestExecRPC(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewExecManager(r, 50*time.Millisecond)

	_, err := m.Call(ctx, "t1", "LIST", "l1", nil, nil, nil, nil, nil, nil, nil, nil, false, 0)
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)

	s := portGreeted(r, "t1", "c", "c1", "v")
	// wait <= 0 falls back to the manager's timeout.
	start := time.Now()
	_, err = m.Call(ctx, "t1", "LIST", "l1", nil, nil, nil, nil, nil, nil, nil, nil, false, 0)
	wantSysErr(t, err, http.StatusGatewayTimeout, syserr.ExecTimeout)
	if time.Since(start) > 5*time.Second {
		t.Fatal("the default wait was not the manager's timeout")
	}

	s.onSend = func(f map[string]any) {
		go m.Complete(protocol.ExecResult{RequestID: f["requestId"].(string), Status: "OK", Execs: []protocol.ExecReport{{ExecID: "e1", State: "RUNNING"}}})
	}
	res, err := m.Call(ctx, "t1", "LIST", "l1", nil, nil, map[string]string{"A": "b"}, nil, nil, nil, nil, []string{"e1"}, true, time.Second)
	if err != nil || res.Status != "OK" || len(res.Execs) != 1 {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if f := s.last(); f["type"] != protocol.TypeExec || f["leaseId"] != "l1" || f["secretFiles"] != true {
		t.Fatalf("frame = %v", f)
	}

	s.onSend = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Call(cctx, "t1", "LIST", "l1", nil, nil, nil, nil, nil, nil, nil, nil, false, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call err = %v", err)
	}
	m.Complete(protocol.ExecResult{RequestID: "stray"})
}

func TestImageBuildRPC(t *testing.T) {
	ctx := context.Background()
	if m := NewImageBuildManager(nil, 0); m.timeout != 15*time.Second {
		t.Fatalf("default timeout = %s", m.timeout)
	}
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewImageBuildManager(r, 50*time.Millisecond)
	image := "qits/x"
	begin := func(ctx context.Context) (protocol.ImageBuildResult, error) {
		return m.Call(ctx, "t1", protocol.ImageBuildOpBegin, "l1", "b1", &image)
	}

	_, err := begin(ctx)
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)

	s := portGreeted(r, "t1", "c", "c1", "v")
	_, err = begin(ctx)
	wantSysErr(t, err, http.StatusGatewayTimeout, syserr.RunnerTimeout)

	address := "tcp://b:1234"
	s.onSend = func(f map[string]any) {
		go m.Complete(protocol.ImageBuildResult{RequestID: f["requestId"].(string), Status: "OK", Address: &address})
	}
	res, err := begin(ctx)
	if err != nil || res.Status != "OK" || *res.Address != address {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if f := s.last(); f["type"] != protocol.TypeImageBuild || f["op"] != "BEGIN" || f["leaseId"] != "l1" || f["buildId"] != "b1" || *f["image"].(*string) != image {
		t.Fatalf("frame = %v", f)
	}

	s.onSend = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := begin(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call err = %v", err)
	}
	if len(m.pending) != 0 {
		t.Fatalf("%d calls still pending", len(m.pending))
	}
	m.Complete(protocol.ImageBuildResult{RequestID: "stray"})
}

// A result arriving after its caller gave up is dropped, and a duplicate never blocks the socket.
func TestRPCCompleteIsNonBlockingForDuplicates(t *testing.T) {
	d := NewDockerManager(nil, time.Second)
	ch := make(chan protocol.DockerResult, 1)
	ch <- protocol.DockerResult{}
	d.pending["r"] = ch
	d.Complete(protocol.DockerResult{RequestID: "r"})
	if _, still := d.pending["r"]; still {
		t.Fatal("a completed request stayed pending")
	}
	e := NewExecManager(nil, time.Second)
	ech := make(chan protocol.ExecResult, 1)
	ech <- protocol.ExecResult{}
	e.pending["r"] = ech
	e.Complete(protocol.ExecResult{RequestID: "r"})
	h := NewHealthManager(nil, time.Second)
	hch := make(chan protocol.HealthReport, 1)
	hch <- protocol.HealthReport{}
	h.pending["r"] = hch
	if !h.Complete(protocol.HealthReport{RequestID: "r"}) {
		t.Fatal("a pending health check was not completed")
	}
}

// TargetSignInSocketTest.aClaudeSignInRunsOnTheRunnerAndTheCodeIsRelayedToIt.
func TestSignInRunsOnTheRunnerAndRelaysTheCode(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	s := portGreeted(r, "t1", "c", "c1", "v")

	v, err := m.Start("t1", "claude", false)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if v.TargetID != "t1" || v.Harness != "claude" || v.State != "STARTING" || v.URL != nil || v.UserCode != nil || v.Detail != nil {
		t.Fatalf("started = %+v", v)
	}
	if f := s.last(); f["type"] != protocol.TypeSignIn || f["signInId"] != v.SignInID || f["harness"] != "claude" {
		t.Fatalf("frame = %v", f)
	}

	_, err = m.Start("t1", "claude", false)
	wantSysErr(t, err, http.StatusConflict, syserr.SignInRunning)

	url := "https://claude.ai/oauth"
	m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: "AWAITING_CODE", URL: &url})
	got, err := m.Get("t1", v.SignInID)
	if err != nil || got.State != "AWAITING_CODE" || got.URL == nil || *got.URL != url {
		t.Fatalf("get = %+v, %v", got, err)
	}

	if _, err := m.SubmitCode("t1", v.SignInID, "the-browser-code#state"); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if f := s.last(); f["type"] != protocol.TypeSignInCode || f["signInId"] != v.SignInID || f["code"] != "the-browser-code#state" {
		t.Fatalf("frame = %v", f)
	}

	m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: "SUCCEEDED"})
	got, _ = m.Get("t1", v.SignInID)
	if got.State != "SUCCEEDED" || got.URL == nil || *got.URL != url || got.Detail != nil {
		t.Fatalf("settled = %+v", got)
	}
	// A settled sign-in takes no more codes, and frees the target for another.
	_, err = m.SubmitCode("t1", v.SignInID, "late")
	wantSysErr(t, err, http.StatusConflict, "")
	again, err := m.Start("t1", "claude", false)
	if err != nil || again.State != "STARTING" || again.SignInID == v.SignInID {
		t.Fatalf("restart = %+v, %v", again, err)
	}
}

// TargetSignInSocketTest.aReportMovesOnlyTheSignInItNames (the harness half is not ported; see
// the report).
func TestSignInProgressMovesOnlyTheSignInItNames(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	portGreeted(r, "t1", "c", "c1", "v")
	portGreeted(r, "t2", "c", "c2", "v")
	v, _ := m.Start("t1", "claude", false)
	detail := "not ours"
	m.OnProgress("t1", protocol.SignInProgress{SignInID: "unknown", State: "FAILED", Detail: &detail})
	m.OnProgress("t2", protocol.SignInProgress{SignInID: v.SignInID, State: "FAILED", Detail: &detail})
	got, _ := m.Get("t1", v.SignInID)
	if got.State != "STARTING" || got.Detail != nil {
		t.Fatalf("a report for another sign-in moved it: %+v", got)
	}
	code := "ABCD-1234"
	m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: "AWAITING_BROWSER", UserCode: &code, Detail: &detail})
	got, _ = m.Get("t1", v.SignInID)
	if got.State != "AWAITING_BROWSER" || *got.UserCode != code || *got.Detail != detail {
		t.Fatalf("progress = %+v", got)
	}
}

// TargetSignInSocketTest.aCancelTellsTheRunnerAndSettlesAtOnce.
func TestSignInCancelTellsTheRunnerAndSettlesAtOnce(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	s := portGreeted(r, "t1", "c", "c1", "v")
	v, _ := m.Start("t1", "kimi", false)
	code := "ABCD-1234"
	m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: "AWAITING_BROWSER", UserCode: &code})

	got, err := m.Cancel("t1", v.SignInID)
	if err != nil || got.State != "CANCELLED" {
		t.Fatalf("cancel = %+v, %v", got, err)
	}
	if f := s.last(); f["type"] != protocol.TypeSignInCancel || f["signInId"] != v.SignInID {
		t.Fatalf("frame = %v", f)
	}
	// Cancelling again answers the settled state; the user code is kept.
	got, err = m.Cancel("t1", v.SignInID)
	if err != nil || got.State != "CANCELLED" || *got.UserCode != code {
		t.Fatalf("second cancel = %+v, %v", got, err)
	}
	if _, err := m.Start("t1", "kimi", false); err != nil {
		t.Fatalf("a cancelled sign-in still holds the target: %v", err)
	}
}

// TargetSignInSocketTest.aRunnerThatDisconnectsFailsItsSignIn.
func TestSignInFailsWhenTheRunnerDisconnects(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	portGreeted(r, "t1", "c", "c1", "v")
	v, _ := m.Start("t1", "claude", false)
	if _, last := r.Unregister(ctx, "c1"); !last {
		t.Fatal("not the last connection")
	}
	m.OnTargetDisconnected("t1")
	m.OnTargetDisconnected("t1") // nothing left to fail
	got, _ := m.Get("t1", v.SignInID)
	if got.State != "FAILED" || got.Detail == nil || *got.Detail != "target runner disconnected" {
		t.Fatalf("after disconnect = %+v", got)
	}
	_, err := m.Start("t1", "claude", false)
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)
	// An offline start leaves nothing behind that would hold the target later.
	portGreeted(r, "t1", "c", "c2", "v")
	if _, err := m.Start("t1", "claude", false); err != nil {
		t.Fatalf("start after reconnect: %v", err)
	}
}

// The runner runs one sign-in per harness: another harness is free, and a disconnect ends them all.
func TestSignInHoldsOnlyItsHarness(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	portGreeted(r, "t1", "c", "c1", "v")
	portGreeted(r, "t2", "c", "c2", "v")
	claude, err := m.Start("t1", "claude", false)
	if err != nil {
		t.Fatalf("claude: %v", err)
	}
	kimi, err := m.Start("t1", "kimi", false)
	if err != nil {
		t.Fatalf("a claude sign-in held kimi: %v", err)
	}
	other, err := m.Start("t2", "claude", false)
	if err != nil {
		t.Fatalf("a sign-in held another target: %v", err)
	}
	m.OnTargetDisconnected("t1")
	for _, id := range []string{claude.SignInID, kimi.SignInID} {
		if got, _ := m.Get("t1", id); got.State != "FAILED" {
			t.Errorf("after disconnect = %+v, want FAILED", got)
		}
	}
	if got, _ := m.Get("t2", other.SignInID); got.State != "STARTING" {
		t.Errorf("the other target's sign-in moved: %+v", got)
	}
	for _, harness := range []string{"claude", "kimi"} {
		if _, err := m.Start("t1", harness, false); err != nil {
			t.Errorf("%s is still held after the disconnect: %v", harness, err)
		}
	}
}

func TestSignInRefusals(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	s := portGreeted(r, "t1", "c", "c1", "v")
	v, _ := m.Start("t1", "claude", false)

	for _, call := range []func() error{
		func() error { _, err := m.Get("t1", "nope"); return err },
		func() error { _, err := m.Get("t2", v.SignInID); return err },
		func() error { _, err := m.SubmitCode("t1", "nope", "c"); return err },
		func() error { _, err := m.SubmitCode("t2", v.SignInID, "c"); return err },
		func() error { _, err := m.Cancel("t1", "nope"); return err },
		func() error { _, err := m.Cancel("t2", v.SignInID); return err },
	} {
		wantSysErr(t, call(), http.StatusNotFound, "")
	}
	// The runner went away between start and code.
	_ = s.Close(1000, "")
	_, err := m.SubmitCode("t1", v.SignInID, "c")
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)
}

// An unfinished sign-in older than the timeout no longer holds the target (Go keeps no sweep: only a
// runner's report makes a sign-in EXPIRED, and the drop after fifteen minutes is not ported).
func TestSignInPastItsTimeoutNoLongerHoldsTheTarget(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, 10*time.Millisecond)
	portGreeted(r, "t1", "c", "c1", "v")
	v, _ := m.Start("t1", "claude", false)
	m.mu.Lock()
	// The runner counts from the start, so progress in between holds the target no longer.
	m.sessions[v.SignInID].StartedAt = time.Now().Add(-time.Minute)
	m.sessions[v.SignInID].UpdatedAt = time.Now().Add(time.Minute)
	m.mu.Unlock()
	if _, err := m.Start("t1", "claude", false); err != nil {
		t.Fatalf("an expired sign-in still holds the target: %v", err)
	}
	m.ResetInMemory()
	if _, err := m.Get("t1", v.SignInID); err == nil {
		t.Fatal("reset kept a sign-in")
	}
}

// TargetSignInSocketTest.aReportMovesOnlyTheSignInItNamesAndNeverItsHarness: a report spelling
// another harness moves the state but never the sign-in's harness.
func TestSignInProgressNeverChangesTheHarness(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(r, time.Minute)
	portGreeted(r, "t1", "c", "c1", "v")
	v, _ := m.Start("t1", "claude", false)
	url := "https://claude.ai/oauth"
	m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, Harness: "kimi", State: "AWAITING_CODE", URL: &url})
	got, _ := m.Get("t1", v.SignInID)
	if got.State != "AWAITING_CODE" || got.Harness != "claude" {
		t.Fatalf("after a kimi report = %+v, want AWAITING_CODE on claude", got)
	}
}

// TargetSignInSocketTest.aCancelTellsTheRunnerAndSettlesAtOnce: a settled sign-in stays settled;
// a runner's late report (SUCCEEDED after a cancel, anything after a failure) moves nothing.
func TestSignInProgressNeverMovesASettledSignIn(t *testing.T) {
	for _, c := range []struct {
		name   string
		settle func(m *SignInManager, id string)
		want   string
	}{
		{"cancelled", func(m *SignInManager, id string) { _, _ = m.Cancel("t1", id) }, "CANCELLED"},
		{"succeeded", func(m *SignInManager, id string) {
			m.OnProgress("t1", protocol.SignInProgress{SignInID: id, State: "SUCCEEDED"})
		}, "SUCCEEDED"},
		{"failed", func(m *SignInManager, id string) {
			m.OnProgress("t1", protocol.SignInProgress{SignInID: id, State: "FAILED"})
		}, "FAILED"},
		{"expired", func(m *SignInManager, id string) {
			m.OnProgress("t1", protocol.SignInProgress{SignInID: id, State: "EXPIRED"})
		}, "EXPIRED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := NewRegistry(time.Minute, 0, 0, nil, nil)
			m := NewSignInManager(r, time.Minute)
			portGreeted(r, "t1", "c", "c1", "v")
			v, _ := m.Start("t1", "kimi", false)
			code := "ABCD-1234"
			m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: "AWAITING_BROWSER", UserCode: &code})
			c.settle(m, v.SignInID)
			// The target is free for a new sign-in, which the late reports must not disturb.
			next, err := m.Start("t1", "kimi", false)
			if err != nil {
				t.Fatalf("restart: %v", err)
			}
			late := "late"
			other := "XXXX-0000"
			for _, st := range []string{"SUCCEEDED", "CANCELLED", "FAILED", "AWAITING_CODE"} {
				m.OnProgress("t1", protocol.SignInProgress{SignInID: v.SignInID, State: st, Detail: &late, UserCode: &other})
			}
			got, _ := m.Get("t1", v.SignInID)
			if got.State != c.want || *got.UserCode != code || got.Detail != nil {
				t.Fatalf("settled sign-in moved: %+v, want %s", got, c.want)
			}
			if _, err := m.Start("t1", "kimi", false); err == nil {
				t.Fatal("a late report on the old sign-in freed the target from the running one")
			}
			if cur, _ := m.Get("t1", next.SignInID); cur.State != "STARTING" {
				t.Fatalf("the running sign-in moved: %+v", cur)
			}
		})
	}
}
