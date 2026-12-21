package terminal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"qits.wohlben.eu/qits-integrations-golib/auth"
)

type socketHarness struct {
	*harness
	srv *httptest.Server
}

func newSocketHarness(t *testing.T) *socketHarness {
	t.Helper()
	h := newHarness(t, nil)
	return &socketHarness{harness: h, srv: newTerminalServer(t, h.m)}
}

func newTerminalServer(t *testing.T, m *Sessions) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("GET /system/api/terminals/{id}", NewSocketHandler(m, " QITS.wohlben.eu ", 0, nil))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// client is a browser-side terminal socket.
type client struct {
	t    *testing.T
	conn *websocket.Conn
	out  *capture
	done chan websocket.StatusCode
}

func (h *socketHarness) dial(t *testing.T, path string, header http.Header) (*client, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	url := "ws" + strings.TrimPrefix(h.srv.URL, "http") + path
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, resp, err
	}
	c := &client{t: t, conn: conn, out: &capture{}, done: make(chan websocket.StatusCode, 1)}
	go func() {
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				c.done <- websocket.CloseStatus(err)
				return
			}
			c.out.Write(string(data))
		}
	}()
	t.Cleanup(func() { _ = conn.CloseNow() })
	return c, resp, nil
}

func (h *socketHarness) attach(t *testing.T, s *Session) *client {
	t.Helper()
	c, _, err := h.dial(t, SocketPathPrefix+s.id.String(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return c
}

func (c *client) send(raw string) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *client) awaitClose() websocket.StatusCode {
	c.t.Helper()
	select {
	case code := <-c.done:
		return code
	case <-time.After(await):
		c.t.Fatal("the socket was never closed")
		return 0
	}
}

func TestKeystrokesReachTheChildAndItsOutputComesBack(t *testing.T) {
	h := newSocketHarness(t)
	c := h.attach(t, h.create(t, execLaunch()))
	c.out.await(t, "fake-terminal ready")
	c.send(`{"type":"data","data":"hello\n"}`)
	c.out.await(t, "echo:hello")
}

func TestASocketResizeReachesTheChildAsSigwinch(t *testing.T) {
	h := newSocketHarness(t)
	c := h.attach(t, h.create(t, execLaunch()))
	c.out.await(t, "fake-terminal ready")
	c.send(`{"type":"resize","cols":132,"rows":50}`)
	c.send(`{"type":"data","data":"nudge\n"}`)
	c.out.await(t, "50 132")
}

func TestAReattachReplaysTheScrollback(t *testing.T) {
	h := newSocketHarness(t)
	s := h.create(t, execLaunch())
	first := h.attach(t, s)
	first.out.await(t, "fake-terminal ready")
	first.send(`{"type":"data","data":"before-the-reload\n"}`)
	first.out.await(t, "echo:before-the-reload")
	_ = first.conn.Close(websocket.StatusGoingAway, "reload")
	eventually(t, "the first client to detach", func() bool { return s.View().AttachedClients == 0 })

	second := h.attach(t, s)
	second.out.await(t, "echo:before-the-reload")
	second.send(`{"type":"data","data":"after\n"}`)
	second.out.await(t, "echo:after")
}

func TestAnExitClosesWith1000SoTheClientDoesNotReconnect(t *testing.T) {
	h := newSocketHarness(t)
	c := h.attach(t, h.create(t, execLaunch()))
	c.out.await(t, "fake-terminal ready")
	c.send(`{"type":"data","data":"crash\n"}`)
	c.out.await(t, "[terminal exited (code 3)]")
	if code := c.awaitClose(); code != websocket.StatusNormalClosure {
		t.Fatalf("close %d", code)
	}
}

func TestAnUnknownTerminalIsToldSoAndClosedCleanly(t *testing.T) {
	h := newSocketHarness(t)
	for _, id := range []string{"11111111-2222-3333-4444-555555555555", "not-a-uuid"} {
		c, _, err := h.dial(t, SocketPathPrefix+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		c.out.await(t, "no longer running")
		if code := c.awaitClose(); code != websocket.StatusNormalClosure {
			t.Fatalf("%s: close %d", id, code)
		}
	}
}

func TestAnUnreadableFrameIsDroppedRatherThanClosingTheSession(t *testing.T) {
	h := newSocketHarness(t)
	c := h.attach(t, h.create(t, execLaunch()))
	c.out.await(t, "fake-terminal ready")
	c.send("this is not json")
	c.send(`{"type":"teleport"}`)
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageBinary, []byte(`{"type":"data","data":"binary\n"}`)); err != nil {
		t.Fatal(err)
	}
	c.send(`{"type":"data","data":"still-here\n"}`)
	c.out.await(t, "echo:still-here")
	if strings.Contains(c.out.text(), "echo:binary") {
		t.Fatal("a binary frame was typed into the terminal")
	}
}

func TestTwoClientsShareOneTerminal(t *testing.T) {
	h := newSocketHarness(t)
	s := h.create(t, execLaunch())
	first, second := h.attach(t, s), h.attach(t, s)
	first.out.await(t, "fake-terminal ready")
	second.out.await(t, "fake-terminal ready")
	first.send(`{"type":"data","data":"from-the-first\n"}`)
	second.out.await(t, "echo:from-the-first")
	if n := s.View().AttachedClients; n != 2 {
		t.Fatalf("attached %d", n)
	}
}

func TestADeleteEndsTheSocketToo(t *testing.T) {
	h := newSocketHarness(t)
	s := h.create(t, execLaunch())
	c := h.attach(t, s)
	c.out.await(t, "fake-terminal ready")
	h.m.Terminate(s.id)
	if code := c.awaitClose(); code <= 0 {
		t.Fatalf("close %d", code)
	}
}

// TerminalOriginUpgradeCheck.
func TestAForeignOriginIsRefusedBeforeTheUpgrade(t *testing.T) {
	h := newSocketHarness(t)
	s := h.create(t, execLaunch())
	_, resp, err := h.dial(t, SocketPathPrefix+s.id.String(), http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: resp=%v err=%v", resp, err)
	}
	if s.View().AttachedClients != 0 {
		t.Fatal("a refused socket attached")
	}
	// A plain GET without the upgrade is answered, not attached.
	res, err := http.Get(h.srv.URL + SocketPathPrefix + s.id.String())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode < 400 {
		t.Fatalf("non-upgrade GET: %d", res.StatusCode)
	}
}

func TestTheBearerSubprotocolIsAccepted(t *testing.T) {
	h := newSocketHarness(t)
	s := h.create(t, execLaunch())
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.srv.URL, "http")+SocketPathPrefix+s.id.String(),
		&websocket.DialOptions{Subprotocols: []string{auth.WebSocketBearerMarker}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if conn.Subprotocol() != auth.WebSocketBearerMarker {
		t.Fatalf("subprotocol %q", conn.Subprotocol())
	}
}

func TestOriginAllowed(t *testing.T) {
	h := NewSocketHandler(nil, "qits.wohlben.eu", time.Second, nil)
	cases := []struct {
		origin, host, fwd string
		want              bool
	}{
		{"", "system.qits.wohlben.eu", "", true},
		{"https://system.qits.wohlben.eu", "system.qits.wohlben.eu:443", "", true},
		{"http://dev-host:8080", "dev-host:8080", "", true},
		{"https://edge.example", "internal:8080", "edge.example", true},
		{"http://localhost:5173", "system.qits.wohlben.eu", "", true},
		{"http://127.0.0.1:5173", "x", "", true},
		{"https://qits.wohlben.eu", "x", "", true},
		{"https://landing.qits.wohlben.eu/", "x", "", true},
		{"https://LANDING.QITS.WOHLBEN.EU", "x", "", true},
		{"http://landing.qits.wohlben.eu", "x", "", false},
		{"https://landing.qits.wohlben.eu:8443", "x", "", false},
		{"https://user@landing.qits.wohlben.eu", "x", "", false},
		{"https://landing.qits.wohlben.eu/app", "x", "", false},
		{"https://evilqits.wohlben.eu", "x", "", false},
		{"https://qits.wohlben.eu.evil.example", "x", "", false},
		{"null", "x", "", false},
		{"://bad", "x", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.fwd != "" {
			r.Header.Set("X-Forwarded-Host", c.fwd)
		}
		if got := h.OriginAllowed(r); got != c.want {
			t.Errorf("Origin %q Host %q XFH %q: %v, want %v", c.origin, c.host, c.fwd, got, c.want)
		}
	}
	// With no origin domain configured only same-host and loopback pass.
	bare := NewSocketHandler(nil, "", 0, nil)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Origin", "https://landing.qits.wohlben.eu")
	if bare.OriginAllowed(r) {
		t.Fatal("no domain configured, yet a platform origin passed")
	}
	if bare.writeTimeout != 5*time.Second || bare.log == nil {
		t.Fatal("defaults")
	}
}

func TestWsSinkClosesOnAFailedWrite(t *testing.T) {
	h := newSocketHarness(t)
	c, _, err := h.dial(t, SocketPathPrefix+uuid.NewString(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.awaitClose()

	// A sink over a connection that is already gone closes itself on the first write.
	srvConn := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		srvConn <- conn
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	cli, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := <-srvConn
	_ = cli.CloseNow()
	_ = conn.CloseNow()
	sink := &wsSink{conn: conn, writeTimeout: 200 * time.Millisecond}
	sink.Write("into the void")
	if sink.IsOpen() {
		t.Fatal("a failed write left the sink open")
	}
	sink.Write("ignored once closed")
	sink.Close(websocket.StatusNormalClosure, "again") // idempotent
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("test ran out of time")
	}
}

func TestItoa(t *testing.T) {
	for v, want := range map[int]string{0: "0", 7: "7", 137: "137", -1: "-1", -255: "-255", 1234567890: "1234567890"} {
		if got := itoa(v); got != want {
			t.Errorf("itoa(%d) = %q", v, got)
		}
	}
}
