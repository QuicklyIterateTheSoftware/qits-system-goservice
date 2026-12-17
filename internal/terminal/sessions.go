package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// Kind identifies whether a terminal runs glances or docker exec.
type Kind string

const (
	KindGlances Kind = "GLANCES"
	KindExec    Kind = "EXEC"
)

// Launch describes how a terminal session was started.
type Launch struct {
	Kind          Kind
	ContainerID   string
	ContainerName string
	Shell         string // "bash" or "sh"
}

// View is the REST representation of a live terminal session (TerminalView.java).
type View struct {
	ID              string         `json:"id"`
	Kind            Kind           `json:"kind"`
	Container       *ContainerView `json:"container"`
	Shell           *string        `json:"shell"`
	CreatedAt       time.Time      `json:"createdAt"`
	CreatedBy       string         `json:"createdBy"`
	AttachedClients int            `json:"attachedClients"`
	SocketPath      string         `json:"socketPath"`
}

// ContainerView identifies the target container for an EXEC terminal.
type ContainerView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Request is the POST /system/api/terminals request payload.
type Request struct {
	Kind      string `json:"kind"`
	Container string `json:"container,omitempty"`
	Shell     string `json:"shell,omitempty"`
}

// OutputSink receives terminal output frames.
type OutputSink interface {
	Write(data string)
	IsOpen() bool
}

// Handle is an attached client's control handle on a session.
type Handle struct {
	session *Session
	sink    OutputSink
	onExit  func(int)
}

func (h *Handle) Input(data []byte)     { h.session.writeInput(data) }
func (h *Handle) Resize(cols, rows int) { h.session.resize(cols, rows) }
func (h *Handle) Detach()               { h.session.detach(h) }

// Session is one running PTY-backed terminal session.
type Session struct {
	id            uuid.UUID
	launch        Launch
	createdAt     time.Time
	createdBy     string
	containerName string // glances container name (empty for EXEC)
	pty           *PTY
	cmd           *exec.Cmd
	scrollMax     int
	onFinished    func(uuid.UUID)

	mu            sync.Mutex
	sinks         map[*Handle]struct{}
	scrollback    []byte
	lastActivity  time.Time
	lastDetached  time.Time
	closed        bool
	exited        bool
	exitCode      int
}

func (s *Session) View() View {
	s.mu.Lock()
	attached := len(s.sinks)
	s.mu.Unlock()
	var c *ContainerView
	var sh *string
	if s.launch.Kind == KindExec {
		c = &ContainerView{ID: s.launch.ContainerID, Name: s.launch.ContainerName}
		shell := s.launch.Shell
		sh = &shell
	}
	return View{
		ID:              s.id.String(),
		Kind:            s.launch.Kind,
		Container:       c,
		Shell:           sh,
		CreatedAt:       s.createdAt,
		CreatedBy:       s.createdBy,
		AttachedClients: attached,
		SocketPath:      SocketPathPrefix + s.id.String(),
	}
}

func (s *Session) startReader() {
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := s.pty.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				s.broadcast(chunk)
			}
			if err != nil {
				break
			}
		}
		exitCode := 0
		if err := s.cmd.Wait(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			} else {
				exitCode = -1
			}
		}
		s.finish(exitCode)
	}()
}

func (s *Session) broadcast(text string) {
	s.mu.Lock()
	s.lastActivity = time.Now()
	s.scrollback = append(s.scrollback, text...)
	if len(s.scrollback) > s.scrollMax && s.scrollMax > 0 {
		s.scrollback = s.scrollback[len(s.scrollback)-s.scrollMax:]
	}
	targets := make([]*Handle, 0, len(s.sinks))
	for h := range s.sinks {
		targets = append(targets, h)
	}
	s.mu.Unlock()
	for _, h := range targets {
		if h.sink.IsOpen() {
			h.sink.Write(text)
		}
	}
}

func (s *Session) finish(exitCode int) {
	s.mu.Lock()
	if s.exited {
		s.mu.Unlock()
		return
	}
	s.exited = true
	s.exitCode = exitCode
	targets := make([]*Handle, 0, len(s.sinks))
	for h := range s.sinks {
		targets = append(targets, h)
	}
	s.sinks = map[*Handle]struct{}{}
	s.mu.Unlock()

	_ = s.pty.Close()
	for _, h := range targets {
		if h.onExit != nil {
			h.onExit(exitCode)
		}
	}
	if s.onFinished != nil {
		s.onFinished(s.id)
	}
}

func (s *Session) attach(sink OutputSink, onExit func(int)) *Handle {
	s.mu.Lock()
	if s.exited || s.closed {
		s.mu.Unlock()
		return nil
	}
	h := &Handle{session: s, sink: sink, onExit: onExit}
	s.sinks[h] = struct{}{}
	s.lastActivity = time.Now()
	s.lastDetached = time.Time{}
	replay := string(s.scrollback)
	s.mu.Unlock()
	if replay != "" && sink.IsOpen() {
		sink.Write(replay)
	}
	return h
}

func (s *Session) detach(h *Handle) {
	s.mu.Lock()
	delete(s.sinks, h)
	if len(s.sinks) == 0 {
		s.lastDetached = time.Now()
	}
	s.mu.Unlock()
}

func (s *Session) writeInput(data []byte) {
	s.mu.Lock()
	if s.exited || s.closed {
		s.mu.Unlock()
		return
	}
	s.lastActivity = time.Now()
	s.mu.Unlock()
	_, _ = s.pty.Write(data)
}

func (s *Session) resize(cols, rows int) {
	s.mu.Lock()
	if s.exited || s.closed {
		s.mu.Unlock()
		return
	}
	s.lastActivity = time.Now()
	s.mu.Unlock()
	_ = s.pty.Resize(cols, rows)
}

func (s *Session) terminate() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(syscall.SIGTERM)
		go func(p *os.Process) {
			time.Sleep(2 * time.Second)
			_ = p.Kill()
		}(s.cmd.Process)
	}
	_ = s.pty.Close()
}

// Sessions manages all live terminal sessions, limits, linger/idle reaping, and boot sweep.
type Sessions struct {
	cfg    config.Config
	docker *dockercli.CLI
	log    *slog.Logger

	mu       sync.Mutex
	sessions map[uuid.UUID]*Session
}

// NewSessions constructs a Sessions registry.
func NewSessions(cfg config.Config, docker *dockercli.CLI, log *slog.Logger) *Sessions {
	if log == nil {
		log = slog.Default()
	}
	return &Sessions{
		cfg:      cfg,
		docker:   docker,
		log:      log,
		sessions: map[uuid.UUID]*Session{},
	}
}

// BootSweep removes orphaned glances containers labelled with this owner from prior runs.
func (m *Sessions) BootSweep(ctx context.Context) {
	if m.docker == nil {
		return
	}
	owner := m.cfg.TerminalOwner
	if owner == "" {
		return
	}
	out, err := m.docker.Run(ctx, []string{
		m.docker.Binary(), "ps", "-aq", "--filter", "label=qits.system.owner=" + owner,
	})
	if err != nil {
		m.log.Warn("terminal boot sweep skipped: docker unavailable", "error", err)
		return
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			ids = append(ids, t)
		}
	}
	if len(ids) == 0 {
		return
	}
	argv := append([]string{m.docker.Binary(), "rm", "-f"}, ids...)
	if _, err := m.docker.Run(ctx, argv); err != nil {
		m.log.Warn("terminal boot sweep could not remove orphaned containers", "count", len(ids), "error", err)
	} else {
		m.log.Info("reaped orphaned terminal containers", "count", len(ids))
	}
}

// List returns all live terminal views ordered by creation time.
func (m *Sessions) List() []View {
	m.mu.Lock()
	out := make([]View, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.View())
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Get looks up a live session by id.
func (m *Sessions) Get(id uuid.UUID) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	return s, ok
}

// Created describes the result of Create.
type Created struct {
	Session *Session
	Fresh   bool
}

// Create opens a new terminal session (or returns the live Glances session with Fresh=false).
func (m *Sessions) Create(launch Launch, createdBy string) (Created, error) {
	m.mu.Lock()
	if launch.Kind == KindGlances {
		for _, existing := range m.sessions {
			if existing.launch.Kind == KindGlances {
				m.mu.Unlock()
				return Created{Session: existing, Fresh: false}, nil
			}
		}
	}
	if m.cfg.TerminalMaxSessions > 0 && len(m.sessions) >= m.cfg.TerminalMaxSessions {
		m.mu.Unlock()
		return Created{}, syserr.Conflict(syserr.TerminalLimitReached,
			fmt.Sprintf("terminal limit of %d reached", m.cfg.TerminalMaxSessions))
	}
	m.mu.Unlock()

	sessionID, err := uuid.Parse(ids.New().String())
	if err != nil {
		sessionID = uuid.New()
	}
	pty, err := OpenPTY(80, 24)
	if err != nil {
		return Created{}, syserr.ServiceUnavailable(syserr.TerminalUnavailable, "could not open PTY: "+err.Error())
	}

	var argv []string
	var containerName string
	switch launch.Kind {
	case KindGlances:
		containerName = "qits-system-glances-" + sessionID.String()[:8]
		argv = []string{
			m.docker.Binary(), "run", "--rm", "-it",
			"--name", containerName,
			"--label", "qits.system.owner=" + m.cfg.TerminalOwner,
			"--pid", "host",
			"--network", "host",
			"-v", "/var/run/docker.sock:/var/run/docker.sock:ro",
			m.cfg.GlancesImage(),
		}
	case KindExec:
		shell := launch.Shell
		if shell == "" {
			shell = "sh"
		}
		argv = []string{m.docker.Binary(), "exec", "-it", launch.ContainerID, shell}
	default:
		_ = pty.Close()
		return Created{}, syserr.BadRequest("unsupported terminal kind: " + string(launch.Kind))
	}

	env := append(m.docker.Env(), "TERM=xterm-256color")
	cmd, err := pty.StartCommand(argv, env)
	if err != nil {
		_ = pty.Close()
		return Created{}, syserr.ServiceUnavailable(syserr.TerminalUnavailable, "could not start terminal: "+err.Error())
	}

	now := time.Now().UTC()
	s := &Session{
		id:            sessionID,
		launch:        launch,
		createdAt:     now,
		createdBy:     createdBy,
		containerName: containerName,
		pty:           pty,
		cmd:           cmd,
		scrollMax:     m.cfg.TerminalReplayBytes,
		sinks:         map[*Handle]struct{}{},
		lastActivity:  now,
		lastDetached:  now,
		onFinished:    m.remove,
	}

	m.mu.Lock()
	m.sessions[sessionID] = s
	m.mu.Unlock()

	s.startReader()
	return Created{Session: s, Fresh: true}, nil
}

// Attach joins a live session and replays its scrollback buffer.
func (m *Sessions) Attach(id uuid.UUID, sink OutputSink, onExit func(int)) *Handle {
	s, ok := m.Get(id)
	if !ok {
		return nil
	}
	return s.attach(sink, onExit)
}

// Terminate stops a live session immediately. Returns false if unknown.
func (m *Sessions) Terminate(id uuid.UUID) bool {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	s.terminate()
	m.removeContainer(s.containerName)
	return true
}

func (m *Sessions) remove(id uuid.UUID) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if ok && s.containerName != "" {
		m.removeContainer(s.containerName)
	}
}

func (m *Sessions) removeContainer(name string) {
	if name == "" || m.docker == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.TerminalCloseTimeout)
		defer cancel()
		_ = m.docker.Attempt(ctx, []string{m.docker.Binary(), "rm", "-f", name}, 0)
	}()
}

// Reap closes idle or unattached-past-linger sessions.
func (m *Sessions) Reap(now time.Time) {
	m.mu.Lock()
	var expired []*Session
	for _, s := range m.sessions {
		s.mu.Lock()
		attached := len(s.sinks)
		lastAct := s.lastActivity
		lastDet := s.lastDetached
		s.mu.Unlock()
		if attached == 0 && !lastDet.IsZero() && m.cfg.TerminalLingerTimeout > 0 && now.Sub(lastDet) >= m.cfg.TerminalLingerTimeout {
			expired = append(expired, s)
			continue
		}
		if m.cfg.TerminalIdleTimeout > 0 && now.Sub(lastAct) >= m.cfg.TerminalIdleTimeout {
			expired = append(expired, s)
		}
	}
	for _, s := range expired {
		delete(m.sessions, s.id)
	}
	m.mu.Unlock()
	for _, s := range expired {
		s.terminate()
		m.removeContainer(s.containerName)
	}
}

// CloseAll terminates every live session during shutdown.
func (m *Sessions) CloseAll() {
	m.mu.Lock()
	all := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		all = append(all, s)
	}
	m.sessions = map[uuid.UUID]*Session{}
	m.mu.Unlock()
	for _, s := range all {
		s.terminate()
		m.removeContainer(s.containerName)
	}
}

// Frame is a parsed client-to-server WebSocket control/data frame (TerminalFrame.java).
type Frame struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// ParseFrame parses one JSON text frame from xterm.js, returning nil if unreadable.
func ParseFrame(raw []byte) *Frame {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	typ, _ := m["type"].(string)
	switch typ {
	case "data":
		data, ok := m["data"].(string)
		if !ok {
			return nil
		}
		return &Frame{Type: "data", Data: data}
	case "resize":
		cols := clampDim(m["cols"], 80, 1, 500)
		rows := clampDim(m["rows"], 24, 1, 200)
		return &Frame{Type: "resize", Cols: cols, Rows: rows}
	default:
		return nil
	}
}

func clampDim(v any, def, minVal, maxVal int) int {
	f, ok := v.(float64)
	if !ok {
		return def
	}
	n := int(f)
	if n < minVal || n > maxVal {
		return def
	}
	return n
}
