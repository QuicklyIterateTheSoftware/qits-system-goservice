package runner

import (
	"context"
	"fmt"
	"sync"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// --- HealthManager (in-flight health check RPCs) ---

type HealthManager struct {
	registry *Registry
	timeout  time.Duration

	mu      sync.Mutex
	pending map[string]chan protocol.HealthReport
}

func NewHealthManager(registry *Registry, timeout time.Duration) *HealthManager {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	return &HealthManager{
		registry: registry,
		timeout:  timeout,
		pending:  map[string]chan protocol.HealthReport{},
	}
}

func (m *HealthManager) Check(ctx context.Context, targetID string) (protocol.HealthReport, error) {
	reqID := ids.New().String()
	ch := make(chan protocol.HealthReport, 1)
	m.mu.Lock()
	m.pending[reqID] = ch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, reqID)
		m.mu.Unlock()
	}()

	if !m.registry.SendToServing(targetID, protocol.BuildHealthCheck(reqID), true) {
		return protocol.HealthReport{}, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}

	timer := time.NewTimer(m.timeout)
	defer timer.Stop()
	select {
	case rep := <-ch:
		return rep, nil
	case <-timer.C:
		return protocol.HealthReport{}, syserr.GatewayTimeout(syserr.RunnerTimeout, "health check timed out after "+m.timeout.String())
	case <-ctx.Done():
		return protocol.HealthReport{}, ctx.Err()
	}
}

func (m *HealthManager) Complete(rep protocol.HealthReport) bool {
	if rep.RequestID == "" {
		return false
	}
	m.mu.Lock()
	ch, ok := m.pending[rep.RequestID]
	if ok {
		delete(m.pending, rep.RequestID)
	}
	m.mu.Unlock()
	if ok {
		select {
		case ch <- rep:
		default:
		}
		return true
	}
	return false
}

// --- DockerManager (in-flight docker RPCs to remote runners) ---

type DockerManager struct {
	registry *Registry
	timeout  time.Duration

	mu      sync.Mutex
	pending map[string]chan protocol.DockerResult
}

func NewDockerManager(registry *Registry, timeout time.Duration) *DockerManager {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &DockerManager{
		registry: registry,
		timeout:  timeout,
		pending:  map[string]chan protocol.DockerResult{},
	}
}

func (m *DockerManager) Call(ctx context.Context, targetID, op string, name *string, tail *int, since *string, argv []string, timeoutSeconds *int) (protocol.DockerResult, error) {
	return m.Do(ctx, targetID, protocol.DockerRequest{Op: op, Name: name, Tail: tail, Since: since, Argv: argv, TimeoutSeconds: timeoutSeconds})
}

// Deadlines of the docker ops the runner runs under a deadline of its own, longer than the
// manager's: the relay waits that long plus a margin before it answers DOCKER_TIMEOUT.
const (
	// DiskUsageWait covers DISK_USAGE and VOLUME_SIZES: docker walks every volume (runner: 120 s).
	DiskUsageWait = 135 * time.Second
	// HostCleanupWait covers the GC_* ops (qits-4262): a prune of a large node (runner: up to 600 s).
	HostCleanupWait = 615 * time.Second
)

// OpWait is how long the relay waits for op's answer at least, beyond the manager's own timeout.
func OpWait(op string) time.Duration {
	switch op {
	case protocol.DockerOpDiskUsage, protocol.DockerOpVolumeSizes:
		return DiskUsageWait
	case protocol.DockerOpGCImages, protocol.DockerOpGCVolumes, protocol.DockerOpGCBuildCache:
		return HostCleanupWait
	default:
		return 0
	}
}

// Do relays one docker frame to the target's serving session and waits for its answer: the
// manager's timeout, or longer for an op with a deadline of its own (OpWait) or an EXEC's
// timeoutSeconds.
func (m *DockerManager) Do(ctx context.Context, targetID string, req protocol.DockerRequest) (protocol.DockerResult, error) {
	reqID := ids.New().String()
	ch := make(chan protocol.DockerResult, 1)
	m.mu.Lock()
	m.pending[reqID] = ch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, reqID)
		m.mu.Unlock()
	}()

	frame := protocol.BuildDockerRequest(reqID, req)
	if !m.registry.SendToServing(targetID, frame, true) {
		return protocol.DockerResult{}, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}

	wait := m.waitFor(req)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res, nil
	case <-timer.C:
		return protocol.DockerResult{}, syserr.GatewayTimeout(syserr.DockerTimeout, fmt.Sprintf("docker %s on target %s timed out", req.Op, targetID))
	case <-ctx.Done():
		return protocol.DockerResult{}, ctx.Err()
	}
}

func (m *DockerManager) waitFor(req protocol.DockerRequest) time.Duration {
	wait := m.timeout
	if d := OpWait(req.Op); d > wait {
		wait = d
	}
	if req.TimeoutSeconds != nil && *req.TimeoutSeconds > 0 {
		if d := time.Duration(*req.TimeoutSeconds)*time.Second + 5*time.Second; d > wait {
			wait = d
		}
	}
	return wait
}

func (m *DockerManager) Complete(res protocol.DockerResult) {
	m.mu.Lock()
	ch, ok := m.pending[res.RequestID]
	if ok {
		delete(m.pending, res.RequestID)
	}
	m.mu.Unlock()
	if ok {
		select {
		case ch <- res:
		default:
		}
	}
}

// --- ExecManager (in-flight lease exec RPCs) ---

type ExecManager struct {
	registry *Registry
	timeout  time.Duration

	mu      sync.Mutex
	pending map[string]chan protocol.ExecResult
}

func NewExecManager(registry *Registry, timeout time.Duration) *ExecManager {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &ExecManager{
		registry: registry,
		timeout:  timeout,
		pending:  map[string]chan protocol.ExecResult{},
	}
}

func (m *ExecManager) Call(ctx context.Context, targetID, op, leaseID string, execID *string, argv []string, env map[string]string, workdir *string, offset *int64, workKey *string, secretEnv *bool, execIDs []string, secretFiles bool, wait time.Duration) (protocol.ExecResult, error) {
	reqID := ids.New().String()
	ch := make(chan protocol.ExecResult, 1)
	m.mu.Lock()
	m.pending[reqID] = ch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, reqID)
		m.mu.Unlock()
	}()

	frame := protocol.BuildExec(reqID, op, leaseID, execID, argv, env, workdir, offset, workKey, secretEnv, execIDs, secretFiles)
	if !m.registry.SendToServing(targetID, frame, true) {
		return protocol.ExecResult{}, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}
	if wait <= 0 {
		wait = m.timeout
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res, nil
	case <-timer.C:
		return protocol.ExecResult{}, syserr.GatewayTimeout(syserr.ExecTimeout, fmt.Sprintf("exec %s on lease %s timed out", op, leaseID))
	case <-ctx.Done():
		return protocol.ExecResult{}, ctx.Err()
	}
}

func (m *ExecManager) Complete(res protocol.ExecResult) {
	m.mu.Lock()
	ch, ok := m.pending[res.RequestID]
	if ok {
		delete(m.pending, res.RequestID)
	}
	m.mu.Unlock()
	if ok {
		select {
		case ch <- res:
		default:
		}
	}
}

// --- SignInManager (in-memory by design: bound to live runner WebSocket) ---

type SignInView struct {
	SignInID  string    `json:"signInId"`
	TargetID  string    `json:"targetId"`
	Harness   string    `json:"harness"`
	State     string    `json:"state"`
	URL       *string   `json:"url"`
	UserCode  *string   `json:"userCode"`
	Detail    *string   `json:"detail"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type SignInManager struct {
	registry *Registry
	timeout  time.Duration

	mu       sync.Mutex
	sessions map[string]*SignInView // by signInId
	byTarget map[string]string      // targetId -> active signInId
}

func NewSignInManager(registry *Registry, timeout time.Duration) *SignInManager {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return &SignInManager{
		registry: registry,
		timeout:  timeout,
		sessions: map[string]*SignInView{},
		byTarget: map[string]string{},
	}
}

func (m *SignInManager) Start(targetID, harness string) (*SignInView, error) {
	now := time.Now().UTC()
	m.mu.Lock()
	if existingID, ok := m.byTarget[targetID]; ok {
		if existing := m.sessions[existingID]; existing != nil && !isTerminalSignIn(existing.State) && now.Sub(existing.UpdatedAt) < m.timeout {
			m.mu.Unlock()
			return nil, syserr.Conflict(syserr.SignInInProgress, "A sign-in is already running on target "+targetID)
		}
	}
	id := ids.New().String()
	v := &SignInView{
		SignInID:  id,
		TargetID:  targetID,
		Harness:   harness,
		State:     "STARTING",
		StartedAt: now,
		UpdatedAt: now,
	}
	m.sessions[id] = v
	m.byTarget[targetID] = id
	m.mu.Unlock()

	if !m.registry.SendToServing(targetID, protocol.BuildSignIn(id, harness), false) {
		m.mu.Lock()
		delete(m.sessions, id)
		if m.byTarget[targetID] == id {
			delete(m.byTarget, targetID)
		}
		m.mu.Unlock()
		return nil, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}
	cp := *v
	return &cp, nil
}

func (m *SignInManager) Get(targetID, signInID string) (*SignInView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.sessions[signInID]
	if !ok || v.TargetID != targetID {
		return nil, syserr.NotFound("No sign-in " + signInID)
	}
	cp := *v
	return &cp, nil
}

func (m *SignInManager) SubmitCode(targetID, signInID, code string) (*SignInView, error) {
	m.mu.Lock()
	v, ok := m.sessions[signInID]
	if !ok || v.TargetID != targetID {
		m.mu.Unlock()
		return nil, syserr.NotFound("No sign-in " + signInID)
	}
	if isTerminalSignIn(v.State) {
		m.mu.Unlock()
		return nil, syserr.Conflict("", "Sign-in "+signInID+" is already "+v.State)
	}
	v.UpdatedAt = time.Now().UTC()
	cp := *v
	m.mu.Unlock()

	if !m.registry.SendToServing(targetID, protocol.BuildSignInCode(signInID, code), true) {
		return nil, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}
	return &cp, nil
}

func (m *SignInManager) Cancel(targetID, signInID string) (*SignInView, error) {
	m.mu.Lock()
	v, ok := m.sessions[signInID]
	if !ok || v.TargetID != targetID {
		m.mu.Unlock()
		return nil, syserr.NotFound("No sign-in " + signInID)
	}
	if !isTerminalSignIn(v.State) {
		v.State = "CANCELLED"
		v.UpdatedAt = time.Now().UTC()
		if m.byTarget[targetID] == signInID {
			delete(m.byTarget, targetID)
		}
	}
	cp := *v
	m.mu.Unlock()

	m.registry.SendToServing(targetID, protocol.BuildSignInCancel(signInID), true)
	return &cp, nil
}

func (m *SignInManager) OnProgress(targetID string, p protocol.SignInProgress) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.sessions[p.SignInID]
	// A report moves only an unsettled sign-in: a runner's late SUCCEEDED after a cancel leaves it
	// CANCELLED. The harness is the one the sign-in was started for, whatever a report spells.
	if !ok || v.TargetID != targetID || isTerminalSignIn(v.State) {
		return
	}
	v.State = p.State
	if p.URL != nil {
		v.URL = p.URL
	}
	if p.UserCode != nil {
		v.UserCode = p.UserCode
	}
	if p.Detail != nil {
		v.Detail = p.Detail
	}
	v.UpdatedAt = time.Now().UTC()
	if isTerminalSignIn(v.State) && m.byTarget[targetID] == p.SignInID {
		delete(m.byTarget, targetID)
	}
}

func (m *SignInManager) OnTargetDisconnected(targetID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byTarget[targetID]
	if !ok {
		return
	}
	if v := m.sessions[id]; v != nil && !isTerminalSignIn(v.State) {
		v.State = "FAILED"
		d := "target runner disconnected"
		v.Detail = &d
		v.UpdatedAt = time.Now().UTC()
	}
	delete(m.byTarget, targetID)
}

// ResetInMemory clears all sign-in sessions (used by tests).
func (m *SignInManager) ResetInMemory() {
	m.mu.Lock()
	m.sessions = map[string]*SignInView{}
	m.byTarget = map[string]string{}
	m.mu.Unlock()
}

func isTerminalSignIn(state string) bool {
	switch state {
	case "SUCCEEDED", "FAILED", "EXPIRED", "CANCELLED":
		return true
	default:
		return false
	}
}
