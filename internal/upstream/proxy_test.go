package upstream_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"qits.wohlben.eu/qits-integrations-golib/toggles"
	"qits.wohlben.eu/qits-system-goservice/internal/upstream"
)

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

// TestProxyToggleHTTPAndWebSocket verifies both HTTP and WebSocket proxying when
// the system-go toggle is false (cutover-off -> forward to legacy Java origin),
// and native Go serving when the toggle flips to true.
func TestProxyToggleHTTPAndWebSocket(t *testing.T) {
	var useGo atomic.Bool

	// Fake qits-toggles server returning current useGo boolean for "system-go".
	togglesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(useGo.Load())
	}))
	t.Cleanup(togglesSrv.Close)

	// Fake legacy Java qits-system origin serving BOTH HTTP and WebSocket echo!
	javaOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				InsecureSkipVerify: true,
				Subprotocols:       []string{"qits.bearer"},
			})
			if err != nil {
				return
			}
			defer conn.CloseNow()
			typ, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), typ, append([]byte("java-ws:"), msg...))
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			return
		}
		w.Header().Set("X-Backend", "java-legacy")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"backend":"java","path":"` + r.URL.Path + `","query":"` + r.URL.RawQuery + `"}`))
	}))
	t.Cleanup(javaOrigin.Close)

	tc, err := toggles.New(toggles.Options{
		URL:          togglesSrv.URL,
		Tokens:       staticToken("test-token"),
		AllowedHosts: []string{togglesSrv.URL},
		CacheFor:     -1,
		Logger:       slog.Default(),
	})
	if err != nil {
		t.Fatalf("new toggles client: %v", err)
	}

	proxy, err := upstream.New(javaOrigin.URL, tc, "system-go", false, slog.Default())
	if err != nil {
		t.Fatalf("new proxy: %v", err)
	}

	// Front server routing through toggle proxy vs native Go handler.
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proxy.UseGo(r.Context()) {
			w.Header().Set("X-Backend", "go-native")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"backend":"go"}`))
			return
		}
		proxy.Forward(w, r)
	}))
	t.Cleanup(front.Close)

	// 1. Toggle OFF -> HTTP proxied to Java legacy origin.
	useGo.Store(false)
	resp, err := http.Get(front.URL + "/system/api/targets?state=RUNNING")
	if err != nil {
		t.Fatalf("GET while toggle off: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.Header.Get("X-Backend") != "java-legacy" {
		t.Fatalf("X-Backend = %q, want java-legacy (body=%s)", resp.Header.Get("X-Backend"), string(body))
	}
	if !strings.Contains(string(body), `"path":"/system/api/targets"`) || !strings.Contains(string(body), `"query":"state=RUNNING"`) {
		t.Fatalf("unexpected proxied HTTP body: %s", string(body))
	}

	// 2. Toggle OFF -> WebSocket upgrade proxied transparently to Java legacy origin!
	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/system/targets/socket"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"qits.bearer"},
	})
	if err != nil {
		t.Fatalf("dial proxied WebSocket: %v", err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte("hello-runner")); err != nil {
		t.Fatalf("write proxied WebSocket: %v", err)
	}
	_, reply, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read proxied WebSocket: %v", err)
	}
	if string(reply) != "java-ws:hello-runner" {
		t.Fatalf("proxied WebSocket reply = %q, want %q", string(reply), "java-ws:hello-runner")
	}

	// 3. Toggle ON -> served natively by Go!
	useGo.Store(true)
	resp2, err := http.Get(front.URL + "/system/api/targets")
	if err != nil {
		t.Fatalf("GET while toggle on: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.Header.Get("X-Backend") != "go-native" {
		t.Fatalf("X-Backend = %q, want go-native (body=%s)", resp2.Header.Get("X-Backend"), string(body2))
	}
}
