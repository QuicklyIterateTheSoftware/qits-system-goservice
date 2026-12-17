package terminal

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"qits.wohlben.eu/qits-integrations-golib/auth"
)

// SocketPathPrefix is the literal WebSocket path prefix advertised in TerminalView.
const SocketPathPrefix = "/system/api/terminals/"

// SocketHandler handles /system/api/terminals/{id} WebSocket upgrades.
type SocketHandler struct {
	sessions     *Sessions
	originDomain string
	writeTimeout time.Duration
	log          *slog.Logger
}

// NewSocketHandler constructs a WebSocket handler for terminal sessions.
func NewSocketHandler(sessions *Sessions, originDomain string, writeTimeout time.Duration, log *slog.Logger) *SocketHandler {
	if writeTimeout <= 0 {
		writeTimeout = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &SocketHandler{
		sessions:     sessions,
		originDomain: strings.ToLower(strings.TrimSpace(originDomain)),
		writeTimeout: writeTimeout,
		log:          log,
	}
}

// OriginAllowed implements TerminalOriginUpgradeCheck: allows same-host, loopback,
// or https://<originDomain> / https://*.<originDomain> with no port/path/userinfo.
func (h *SocketHandler) OriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Compare against X-Forwarded-Host or Host.
	reqHost := r.Header.Get("X-Forwarded-Host")
	if reqHost == "" {
		reqHost = r.Host
	}
	reqHost = strings.ToLower(strings.Split(reqHost, ":")[0])
	if host == reqHost {
		return true
	}
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if h.originDomain != "" &&
		strings.EqualFold(u.Scheme, "https") &&
		u.Port() == "" &&
		u.User == nil &&
		(u.Path == "" || u.Path == "/") &&
		(host == h.originDomain || strings.HasSuffix(host, "."+h.originDomain)) {
		return true
	}
	return false
}

// ServeHTTP validates roles and Origin, upgrades the WebSocket, and bridges it to the PTY.
func (h *SocketHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.OriginAllowed(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	// Accept qits.bearer subprotocol when offered (direct ingress).
	opts := &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin already strictly verified above.
		Subprotocols:       []string{auth.WebSocketBearerMarker},
	}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	idStr := r.PathValue("id")
	sessionID, parseErr := uuid.Parse(idStr)
	sink := &wsSink{conn: conn, writeTimeout: h.writeTimeout}

	var handle *Handle
	if parseErr == nil {
		handle = h.sessions.Attach(sessionID, sink, func(exitCode int) {
			if sink.IsOpen() {
				sink.Write("\r\n\x1b[33m[terminal exited (code " + itoa(exitCode) + ")]\x1b[0m\r\n")
				sink.Close(websocket.StatusNormalClosure, "terminal exited")
			}
		})
	}
	if handle == nil {
		sink.Write("\r\n\x1b[33m[this terminal is no longer running]\x1b[0m\r\n")
		sink.Close(websocket.StatusNormalClosure, "no such terminal")
		return
	}
	defer handle.Detach()

	// Keepalive ping every 30s.
	pingDone := make(chan struct{})
	defer close(pingDone)
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingDone:
				return
			case <-ticker.C:
				pctx, cancel := context.WithTimeout(context.Background(), h.writeTimeout)
				err := conn.Ping(pctx)
				cancel()
				if err != nil {
					return
				}
			}
		}
	}()

	for {
		typ, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		frame := ParseFrame(data)
		if frame == nil {
			continue
		}
		switch frame.Type {
		case "data":
			handle.Input([]byte(frame.Data))
		case "resize":
			handle.Resize(frame.Cols, frame.Rows)
		}
	}
}

type wsSink struct {
	conn         *websocket.Conn
	writeTimeout time.Duration
	mu           sync.Mutex
	closed       bool
}

func (s *wsSink) Write(data string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), s.writeTimeout)
	err := s.conn.Write(ctx, websocket.MessageText, []byte(data))
	cancel()
	if err != nil {
		s.Close(websocket.StatusInternalError, "write timed out")
	}
}

func (s *wsSink) IsOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

func (s *wsSink) Close(code websocket.StatusCode, reason string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.conn.Close(code, reason)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
