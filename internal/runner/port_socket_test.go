package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// portCallbacks is a TargetCallbacks that maps client ids to targets and records each call.
type portCallbacks struct {
	targets   map[string]string
	lookupErr error
	registry  *Registry

	mu           sync.Mutex
	hellos       []protocol.Hello
	inventories  []protocol.Inventory
	usages       []protocol.NodeUsage
	logins       []protocol.LoginState
	health       []protocol.HealthReport
	exited       []protocol.ExecExited
	readies      []protocol.UpgradeReady
	disconnected []string
}

func (c *portCallbacks) FindTargetIDByClientID(_ context.Context, clientID string) (string, bool, error) {
	if c.lookupErr != nil {
		return "", false, c.lookupErr
	}
	id, ok := c.targets[clientID]
	return id, ok, nil
}

func (c *portCallbacks) OnHello(ctx context.Context, targetID, connID string, hello protocol.Hello) {
	// The domain greets the connection, as the targets service does.
	c.registry.MarkGreeted(ctx, connID, hello.RunnerVersion, hello.Capabilities, "")
	c.mu.Lock()
	c.hellos = append(c.hellos, hello)
	c.mu.Unlock()
}

func (c *portCallbacks) OnInventory(_ context.Context, _ string, inv protocol.Inventory) {
	c.mu.Lock()
	c.inventories = append(c.inventories, inv)
	c.mu.Unlock()
}

func (c *portCallbacks) OnUsage(_ context.Context, _ string, u protocol.NodeUsage) {
	c.mu.Lock()
	c.usages = append(c.usages, u)
	c.mu.Unlock()
}

func (c *portCallbacks) OnLoginState(_ context.Context, _ string, l protocol.LoginState) {
	c.mu.Lock()
	c.logins = append(c.logins, l)
	c.mu.Unlock()
}

func (c *portCallbacks) OnHealthChecked(_ context.Context, _ string, r protocol.HealthReport) {
	c.mu.Lock()
	c.health = append(c.health, r)
	c.mu.Unlock()
}

func (c *portCallbacks) OnExecExited(_ context.Context, _ string, e protocol.ExecExited) {
	c.mu.Lock()
	c.exited = append(c.exited, e)
	c.mu.Unlock()
}

func (c *portCallbacks) OnUpgradeReady(_ context.Context, _, _ string, u protocol.UpgradeReady) {
	c.mu.Lock()
	c.readies = append(c.readies, u)
	c.mu.Unlock()
}

func (c *portCallbacks) OnDisconnected(_ context.Context, targetID string) {
	c.mu.Lock()
	c.disconnected = append(c.disconnected, targetID)
	c.mu.Unlock()
}

func (c *portCallbacks) count(f func() int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return f()
}

type portSocket struct {
	url      string
	registry *Registry
	cb       *portCallbacks
	health   *HealthManager
	docker   *DockerManager
	execs    *ExecManager
	builds   *ImageBuildManager
	signIns  *SignInManager
}

// startPortSocket serves the runner socket behind a stand-in for the auth middleware: the test
// names the subject and roles in headers, and no X-Sub header means no claims at all.
func startPortSocket(t *testing.T) *portSocket {
	t.Helper()
	reg := NewRegistry(time.Minute, 0, 0, nil, nil)
	cb := &portCallbacks{targets: map[string]string{"client-1": "t1"}, registry: reg}
	p := &portSocket{
		registry: reg,
		cb:       cb,
		health:   NewHealthManager(reg, time.Second),
		docker:   NewDockerManager(reg, time.Second),
		execs:    NewExecManager(reg, time.Second),
		builds:   NewImageBuildManager(reg, time.Second),
		signIns:  NewSignInManager(reg, time.Minute),
	}
	h := NewSocketHandler(reg, p.health, p.docker, p.execs, p.builds, p.signIns, cb, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sub, ok := r.Header["X-Sub"]; ok {
			c := &auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: sub[0]}}
			if roles := r.Header.Get("X-Roles"); roles != "" {
				c.Groups = strings.Split(roles, ",")
			}
			r = r.WithContext(auth.WithClaims(r.Context(), c))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	p.url = "ws" + strings.TrimPrefix(srv.URL, "http") + protocol.SocketPath
	return p
}

func (p *portSocket) dial(t *testing.T, sub, roles string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	h := http.Header{}
	if sub != "-" {
		h.Set("X-Sub", sub)
		h.Set("X-Roles", roles)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, p.url, &websocket.DialOptions{HTTPHeader: h})
	if c != nil {
		c.SetReadLimit(protocol.MaxMessageSize)
		t.Cleanup(func() { c.CloseNow() })
	}
	return c, resp, err
}

func portSend(t *testing.T, c *websocket.Conn, frame any) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func portRead(t *testing.T, c *websocket.Conn) (map[string]any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("frame %s: %v", data, err)
	}
	return m, nil
}

func portWait(t *testing.T, desc string, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !pred() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSocketRefusesCallersWithoutTheRunnerRole(t *testing.T) {
	p := startPortSocket(t)
	for _, c := range []struct {
		name, sub, roles string
		want             int
	}{
		{"no token", "-", "", http.StatusUnauthorized},
		{"wrong role", "client-1", "qits:user", http.StatusForbidden},
		{"no subject", "", "qits:target-runner", http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, resp, err := p.dial(t, c.sub, c.roles)
			if err == nil || resp == nil || resp.StatusCode != c.want {
				t.Fatalf("dial err = %v, resp = %v, want %d", err, resp, c.want)
			}
		})
	}
}

// TargetRunnerSocketTest.aDialWhoseSubjectIsNoTargetIsToldItIsDeleted.
func TestSocketClosesADialWhoseSubjectIsNoTarget(t *testing.T) {
	p := startPortSocket(t)
	for _, roles := range []string{"qits:target-runner", "qits:system", "qits:admin"} {
		c, _, err := p.dial(t, "no-such-client", roles)
		if err != nil {
			t.Fatalf("%s: dial: %v", roles, err)
		}
		_, err = portRead(t, c)
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.StatusPolicyViolation || ce.Reason != "RUNNER_DELETED" {
			t.Fatalf("%s: close = %v", roles, err)
		}
	}
}

func TestSocketClosesWhenTheTargetLookupFails(t *testing.T) {
	p := startPortSocket(t)
	p.cb.lookupErr = errors.New("db down")
	c, _, err := p.dial(t, "client-1", "qits:target-runner")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, err = portRead(t, c)
	if websocket.CloseStatus(err) != websocket.StatusInternalError {
		t.Fatalf("close = %v", err)
	}
}

// Every inbound frame type reaches its handler; malformed ones are dropped without closing the
// socket, and the drop of the last connection fails its sign-in and reports the disconnect.
func TestSocketDispatchesEveryFrameType(t *testing.T) {
	p := startPortSocket(t)
	c, _, err := p.dial(t, "client-1", "qits:target-runner")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	portSend(t, c, map[string]any{"type": protocol.TypeHello, "runnerVersion": "2026.1", "slots": 4})
	portWait(t, "greeting", func() bool { return p.registry.Connected("t1") })

	// Malformed and unknown frames are ignored, and binary frames skipped.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageBinary, []byte(`{"type":"usage"}`))
	_ = c.Write(ctx, websocket.MessageText, []byte(`not json`))
	for _, f := range []map[string]any{
		{"type": "something-new"},
		{"type": protocol.TypeHeartbeat},
		{"type": protocol.TypeInventory},
		{"type": protocol.TypeSignInProgress},
		{"type": protocol.TypeDockerResult},
		{"type": protocol.TypeExecResult},
		{"type": protocol.TypeImageBuildResult},
		{"type": protocol.TypeExecExited},
	} {
		portSend(t, c, f)
	}

	portSend(t, c, map[string]any{"type": protocol.TypeInventory, "leases": []any{map[string]any{"leaseId": "l1", "state": "RUNNING"}}})
	portSend(t, c, map[string]any{"type": protocol.TypeUsage, "cpuCount": 8})
	portSend(t, c, map[string]any{"type": protocol.TypeLoginState, "claude": "present"})
	portSend(t, c, map[string]any{"type": protocol.TypeHealthChecked, "requestId": "stray", "ok": true})
	portSend(t, c, map[string]any{"type": protocol.TypeExecExited, "leaseId": "l1", "execId": "e1", "state": "exited", "exitCode": 0})
	portSend(t, c, map[string]any{"type": protocol.TypeUpgradeReady, "version": "2026.1222.203357"})
	portWait(t, "every callback", func() bool {
		return p.cb.count(func() int {
			return len(p.cb.inventories) + len(p.cb.usages) + len(p.cb.logins) + len(p.cb.health) + len(p.cb.exited) + len(p.cb.readies)
		}) == 6
	})
	p.cb.mu.Lock()
	if len(p.cb.hellos) != 1 || p.cb.hellos[0].Slots != 4 || p.cb.inventories[0].Leases[0].LeaseID != "l1" ||
		*p.cb.usages[0].CPUCount != 8 || p.cb.logins[0].Claude != "PRESENT" || p.cb.exited[0].Report.ExecID != "e1" ||
		p.cb.readies[0].Version == nil || *p.cb.readies[0].Version != "2026.1222.203357" {
		p.cb.mu.Unlock()
		t.Fatalf("callbacks = %+v", p.cb)
	}
	p.cb.mu.Unlock()
	if !p.registry.LoginSeen("t1") {
		t.Fatal("a loginState frame did not mark the login seen")
	}

	// The RPC answers complete their pending calls through the socket.
	go func() {
		reply := func(frame map[string]any) {
			raw, _ := json.Marshal(frame)
			_ = c.Write(context.Background(), websocket.MessageText, raw)
		}
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var f map[string]any
			if json.Unmarshal(data, &f) != nil {
				continue
			}
			switch f["type"] {
			case protocol.TypeHealthCheck:
				reply(map[string]any{"type": protocol.TypeHealthChecked, "requestId": f["requestId"], "ok": true})
			case protocol.TypeDocker:
				reply(map[string]any{"type": protocol.TypeDockerResult, "requestId": f["requestId"], "status": "ok", "body": "[]"})
			case protocol.TypeExec:
				reply(map[string]any{"type": protocol.TypeExecResult, "requestId": f["requestId"], "status": "ok", "text": "hi"})
			case protocol.TypeImageBuild:
				reply(map[string]any{"type": protocol.TypeImageBuildResult, "requestId": f["requestId"], "status": "ok", "address": "tcp://b:1234", "detail": nil})
			case protocol.TypeSignIn:
				reply(map[string]any{"type": protocol.TypeSignInProgress, "signInId": f["signInId"], "state": "awaiting_code"})
			}
		}
	}()
	rctx := context.Background()
	if rep, err := p.health.Check(rctx, "t1"); err != nil || !rep.OK {
		t.Fatalf("health = %+v, %v", rep, err)
	}
	if res, err := p.docker.Call(rctx, "t1", "PS", nil, nil, nil, nil, nil); err != nil || res.Status != "OK" || *res.Body != "[]" {
		t.Fatalf("docker = %+v, %v", res, err)
	}
	if res, err := p.builds.Call(rctx, "t1", protocol.ImageBuildOpEnd, "l1", "b1", nil); err != nil || res.Status != "OK" || *res.Address != "tcp://b:1234" {
		t.Fatalf("image build = %+v, %v", res, err)
	}
	if res, err := p.execs.Call(rctx, "t1", "LOG_PAGE", "l1", nil, nil, nil, nil, nil, nil, nil, nil, false, time.Second); err != nil || *res.Text != "hi" {
		t.Fatalf("exec = %+v, %v", res, err)
	}
	v, err := p.signIns.Start("t1", "claude", false)
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	portWait(t, "sign-in progress", func() bool {
		got, _ := p.signIns.Get("t1", v.SignInID)
		return got != nil && got.State == "AWAITING_CODE"
	})

	// The runner goes: its sign-in fails and the target is reported disconnected.
	c.Close(websocket.StatusNormalClosure, "bye")
	portWait(t, "disconnect", func() bool {
		return p.cb.count(func() int { return len(p.cb.disconnected) }) == 1
	})
	got, _ := p.signIns.Get("t1", v.SignInID)
	if got.State != "FAILED" {
		t.Fatalf("sign-in after disconnect = %+v", got)
	}
	if p.registry.Connected("t1") {
		t.Fatal("still connected after close")
	}
}

// A connection that never said hello is not the target's last runner: its drop reports nothing.
func TestSocketUngreetedDropReportsNoDisconnect(t *testing.T) {
	p := startPortSocket(t)
	c, _, err := p.dial(t, "client-1", "qits:target-runner")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	portSend(t, c, map[string]any{"type": protocol.TypeHeartbeat})
	c.Close(websocket.StatusNormalClosure, "")
	portWait(t, "unregister", func() bool {
		p.registry.mu.Lock()
		defer p.registry.mu.Unlock()
		return len(p.registry.byConnID) == 0
	})
	if n := p.cb.count(func() int { return len(p.cb.disconnected) }); n != 0 {
		t.Fatalf("disconnected reported %d times", n)
	}
}

// The service's frames reach the runner whole, a large one (an estate) in fragments, and a closed
// sender refuses to send.
func TestSocketSenderWritesLargeFramesAndRefusesAfterClose(t *testing.T) {
	p := startPortSocket(t)
	c, _, err := p.dial(t, "client-1", "qits:target-runner")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	portSend(t, c, map[string]any{"type": protocol.TypeHello, "runnerVersion": "v"})
	portWait(t, "greeting", func() bool { return p.registry.Connected("t1") })
	s := p.registry.Serving("t1")

	big := strings.Repeat("x", 3*maxWSFrameBytes+17)
	if err := s.Sender.Send(protocol.BuildEstate([]map[string]any{{"leaseId": big}}, nil, nil, nil, "")); err != nil {
		t.Fatalf("send: %v", err)
	}
	f, err := portRead(t, c)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if f["type"] != protocol.TypeEstate || f["leases"].([]any)[0].(map[string]any)["leaseId"] != big {
		t.Fatal("the large estate arrived damaged")
	}
	if err := s.Sender.Send(map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("an unencodable frame was sent")
	}
	// The runner reads on, so it answers the close handshake.
	seen := make(chan error, 1)
	go func() {
		_, _, err := c.Read(context.Background())
		seen <- err
	}()
	if err := s.Sender.Close(1000, "done"); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := s.Sender.Close(1000, "again"); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if s.Sender.IsOpen() {
		t.Fatal("a closed sender is open")
	}
	if err := s.Sender.Send(protocol.BuildHeartbeat()); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("send after close err = %v", err)
	}
	if err := <-seen; websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("runner saw %v", err)
	}
}
