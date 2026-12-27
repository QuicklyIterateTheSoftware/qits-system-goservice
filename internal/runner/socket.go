package runner

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// TargetCallbacks bridges WebSocket frames to the targets domain controller.
type TargetCallbacks interface {
	FindTargetIDByClientID(ctx context.Context, clientID string) (string, bool, error)
	OnHello(ctx context.Context, targetID, connID string, hello protocol.Hello)
	OnInventory(ctx context.Context, targetID string, inv protocol.Inventory)
	OnUsage(ctx context.Context, targetID string, usage protocol.NodeUsage)
	OnLoginState(ctx context.Context, targetID string, login protocol.LoginState)
	OnHealthChecked(ctx context.Context, targetID string, rep protocol.HealthReport)
	OnExecExited(ctx context.Context, targetID string, exited protocol.ExecExited)
	// OnUpgradeReady: a runner that pulls before it drains pulled the version it names (qits-4786).
	OnUpgradeReady(ctx context.Context, targetID, connID string, ready protocol.UpgradeReady)
	OnDisconnected(ctx context.Context, targetID string)
}

// SocketHandler serves /system/targets/socket for the target runner (qits-system-runner-godaemon).
type SocketHandler struct {
	registry *Registry
	health   *HealthManager
	docker   *DockerManager
	execs    *ExecManager
	builds   *ImageBuildManager
	signIns  *SignInManager
	cb       TargetCallbacks
	log      *slog.Logger
}

func NewSocketHandler(registry *Registry, health *HealthManager, docker *DockerManager, execs *ExecManager, builds *ImageBuildManager, signIns *SignInManager, cb TargetCallbacks, log *slog.Logger) *SocketHandler {
	if log == nil {
		log = slog.Default()
	}
	return &SocketHandler{
		registry: registry,
		health:   health,
		docker:   docker,
		execs:    execs,
		builds:   builds,
		signIns:  signIns,
		cb:       cb,
		log:      log,
	}
}

func (h *SocketHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	claims := auth.ClaimsFrom(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !claims.HasRole("qits:target-runner") && !claims.HasRole("qits:system") && !claims.HasRole("qits:admin") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	clientID := claims.Subject
	if clientID == "" {
		http.Error(w, "missing subject", http.StatusForbidden)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(protocol.MaxMessageSize)
	defer conn.CloseNow()

	targetID, found, err := h.cb.FindTargetIDByClientID(r.Context(), clientID)
	if err != nil {
		h.log.Warn("failed looking up target for runner socket", "clientId", clientID, "error", err)
		_ = conn.Close(websocket.StatusInternalError, "lookup failed")
		return
	}
	if !found {
		_ = conn.Close(websocket.StatusPolicyViolation, "RUNNER_DELETED")
		return
	}

	sender := newWSSender(conn)
	h.registry.Register(targetID, clientID, sender)
	defer func() {
		_, wasLast := h.registry.Unregister(context.Background(), sender.ID())
		if wasLast {
			h.signIns.OnTargetDisconnected(targetID)
			h.cb.OnDisconnected(context.Background(), targetID)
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
		h.registry.Touch(sender.ID())
		env, err := protocol.DecodeEnvelope(data)
		if err != nil {
			h.log.Warn("malformed runner frame", "targetId", targetID, "error", err)
			continue
		}
		h.dispatch(r.Context(), targetID, sender.ID(), env)
	}
}

func (h *SocketHandler) dispatch(ctx context.Context, targetID, connID string, env protocol.Envelope) {
	switch env.Type {
	case protocol.TypeHello:
		hello := protocol.DecodeHello(env.Raw)
		h.cb.OnHello(ctx, targetID, connID, hello)
	case protocol.TypeHeartbeat:
		// Touch already updated lastHeardAt.
	case protocol.TypeUpgradeReady:
		h.cb.OnUpgradeReady(ctx, targetID, connID, protocol.DecodeUpgradeReady(env.Raw))
	case protocol.TypeInventory:
		inv, err := protocol.DecodeInventory(env.Raw)
		if err != nil {
			h.log.Warn("malformed inventory frame", "targetId", targetID, "error", err)
			return
		}
		h.cb.OnInventory(ctx, targetID, inv)
	case protocol.TypeUsage:
		usage := protocol.DecodeNodeUsage(env.Raw)
		h.cb.OnUsage(ctx, targetID, usage)
	case protocol.TypeLoginState:
		h.registry.MarkLoginSeen(targetID)
		login := protocol.DecodeLoginState(env.Raw)
		h.cb.OnLoginState(ctx, targetID, login)
	case protocol.TypeHealthChecked:
		rep := protocol.DecodeHealthChecked(env.Raw)
		h.health.Complete(rep)
		h.cb.OnHealthChecked(ctx, targetID, rep)
	case protocol.TypeSignInProgress:
		p, err := protocol.DecodeSignInProgress(env.Raw)
		if err != nil {
			h.log.Warn("malformed signInProgress frame", "targetId", targetID, "error", err)
			return
		}
		h.signIns.OnProgress(targetID, p)
	case protocol.TypeDockerResult:
		res, err := protocol.DecodeDockerResult(env.Raw)
		if err != nil {
			h.log.Warn("malformed docker-result frame", "targetId", targetID, "error", err)
			return
		}
		h.docker.Complete(res)
	case protocol.TypeExecResult:
		res, err := protocol.DecodeExecResult(env.Raw)
		if err != nil {
			h.log.Warn("malformed exec-result frame", "targetId", targetID, "error", err)
			return
		}
		h.execs.Complete(res)
	case protocol.TypeImageBuildResult:
		res, err := protocol.DecodeImageBuildResult(env.Raw)
		if err != nil {
			h.log.Warn("malformed image-build-result frame", "targetId", targetID, "error", err)
			return
		}
		h.builds.Complete(res)
	case protocol.TypeExecExited:
		exited, err := protocol.DecodeExecExited(env.Raw)
		if err != nil {
			h.log.Warn("malformed exec-exited frame", "targetId", targetID, "error", err)
			return
		}
		h.cb.OnExecExited(ctx, targetID, exited)
	default:
		h.log.Debug("ignoring unknown runner frame type", "targetId", targetID, "type", env.Type)
	}
}

type wsSender struct {
	id     string
	conn   *websocket.Conn
	mu     sync.Mutex
	closed bool
}

func newWSSender(conn *websocket.Conn) *wsSender {
	return &wsSender{
		id:   ids.New().String(),
		conn: conn,
	}
}

func (s *wsSender) ID() string { return s.id }

const maxWSFrameBytes = 32 * 1024

func (s *wsSender) Send(frame map[string]any) error {
	raw, err := protocol.Encode(frame)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return websocket.CloseError{Code: websocket.StatusGoingAway}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if len(raw) <= maxWSFrameBytes {
		return s.conn.Write(ctx, websocket.MessageText, raw)
	}
	w, err := s.conn.Writer(ctx, websocket.MessageText)
	if err != nil {
		return err
	}
	for len(raw) > 0 {
		n := len(raw)
		if n > maxWSFrameBytes {
			n = maxWSFrameBytes
		}
		if _, err := w.Write(raw[:n]); err != nil {
			_ = w.Close()
			return err
		}
		raw = raw[n:]
	}
	return w.Close()
}

func (s *wsSender) Close(code int, reason string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	return s.conn.Close(websocket.StatusCode(code), reason)
}

func (s *wsSender) IsOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}
