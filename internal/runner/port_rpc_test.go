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
	h := NewHealthManager(nil, time.Second)
	hch := make(chan protocol.HealthReport, 1)
	hch <- protocol.HealthReport{}
	h.pending["r"] = hch
	if !h.Complete(protocol.HealthReport{RequestID: "r"}) {
		t.Fatal("a pending health check was not completed")
	}
}
