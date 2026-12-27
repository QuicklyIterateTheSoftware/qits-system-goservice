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

// inflight is the calls to runners that wait for their answer, by request id.
type inflight[T any] struct {
	registry *Registry

	mu      sync.Mutex
	pending map[string]chan T
}

func newInflight[T any](registry *Registry) inflight[T] {
	return inflight[T]{registry: registry, pending: map[string]chan T{}}
}

// call sends the frame made for a new request id to the target's serving runner, a draining one
// too, and waits for its answer: late is the error once wait is over.
func (c *inflight[T]) call(ctx context.Context, targetID string, frame func(requestID string) map[string]any, wait time.Duration, late func() error) (none T, _ error) {
	reqID := ids.New().String()
	ch := make(chan T, 1)
	c.mu.Lock()
	c.pending[reqID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
	}()

	if !c.registry.SendToServing(targetID, frame(reqID), true) {
		return none, syserr.Conflict(syserr.TargetOffline, "Target "+targetID+" is not connected")
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res, nil
	case <-timer.C:
		return none, late()
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// complete hands res to the call that waits for it, and reports whether one does. It never blocks.
func (c *inflight[T]) complete(requestID string, res T) bool {
	c.mu.Lock()
	ch, ok := c.pending[requestID]
	delete(c.pending, requestID)
	c.mu.Unlock()
	if ok {
		select {
		case ch <- res:
		default:
		}
	}
	return ok
}

// --- HealthManager (in-flight health check RPCs) ---

type HealthManager struct {
	inflight[protocol.HealthReport]
	timeout time.Duration
}

func NewHealthManager(registry *Registry, timeout time.Duration) *HealthManager {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	return &HealthManager{inflight: newInflight[protocol.HealthReport](registry), timeout: timeout}
}

func (m *HealthManager) Check(ctx context.Context, targetID string) (protocol.HealthReport, error) {
	return m.call(ctx, targetID, protocol.BuildHealthCheck, m.timeout, func() error {
		return syserr.GatewayTimeout(syserr.RunnerTimeout, "health check timed out after "+m.timeout.String())
	})
}

func (m *HealthManager) Complete(rep protocol.HealthReport) bool {
	return m.complete(rep.RequestID, rep)
}

// --- DockerManager (in-flight docker RPCs to remote runners) ---

type DockerManager struct {
	inflight[protocol.DockerResult]
	timeout time.Duration
}

func NewDockerManager(registry *Registry, timeout time.Duration) *DockerManager {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &DockerManager{inflight: newInflight[protocol.DockerResult](registry), timeout: timeout}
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
	frame := func(requestID string) map[string]any { return protocol.BuildDockerRequest(requestID, req) }
	return m.call(ctx, targetID, frame, m.waitFor(req), func() error {
		return syserr.GatewayTimeout(syserr.DockerTimeout, fmt.Sprintf("docker %s on target %s timed out", req.Op, targetID))
	})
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

func (m *DockerManager) Complete(res protocol.DockerResult) { m.complete(res.RequestID, res) }

// --- ImageBuildManager (in-flight image build RPCs, qits-5338) ---

type ImageBuildManager struct {
	inflight[protocol.ImageBuildResult]
	timeout time.Duration
}

// NewImageBuildManager waits timeout for each answer: a begin may have to start the node's builder.
func NewImageBuildManager(registry *Registry, timeout time.Duration) *ImageBuildManager {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &ImageBuildManager{inflight: newInflight[protocol.ImageBuildResult](registry), timeout: timeout}
}

// Call begins or ends (op) the build buildID of a lease on the target; image is nil for an END. A
// late answer is a 504: the caller asks again, which the runner answers the same.
func (m *ImageBuildManager) Call(ctx context.Context, targetID, op, leaseID, buildID string, image *string) (protocol.ImageBuildResult, error) {
	frame := func(requestID string) map[string]any {
		return protocol.BuildImageBuild(requestID, op, leaseID, buildID, image)
	}
	return m.call(ctx, targetID, frame, m.timeout, func() error {
		return syserr.GatewayTimeout(syserr.RunnerTimeout, fmt.Sprintf("image build %s %s in lease %s timed out", op, buildID, leaseID))
	})
}

func (m *ImageBuildManager) Complete(res protocol.ImageBuildResult) { m.complete(res.RequestID, res) }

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
	SignInID  string
	TargetID  string
	Harness   string
	State     string
	URL       *string
	UserCode  *string
	Detail    *string
	StartedAt time.Time
	UpdatedAt time.Time
}

// signInSlot is what one sign-in holds: a runner runs one per harness.
type signInSlot struct{ targetID, harness string }

type SignInManager struct {
	registry *Registry
	timeout  time.Duration

	mu       sync.Mutex
	sessions map[string]*SignInView // by signInId
	active   map[signInSlot]string  // -> active signInId
}

func NewSignInManager(registry *Registry, timeout time.Duration) *SignInManager {
	if timeout <= 0 {
		timeout = 10*time.Minute + 30*time.Second // the runners' 10 minutes and a margin
	}
	return &SignInManager{
		registry: registry,
		timeout:  timeout,
		sessions: map[string]*SignInView{},
		active:   map[signInSlot]string{},
	}
}

// Start asks the serving runner for a sign-in. renew asks for one although the login is present, and
// is refused for a runner that cannot: it would ignore renew and report SUCCEEDED (qits-4997).
func (m *SignInManager) Start(targetID, harness string, renew bool) (*SignInView, error) {
	now := time.Now().UTC()
	slot := signInSlot{targetID, harness}
	m.mu.Lock()
	if existingID, ok := m.active[slot]; ok {
		// From the start, as the runner counts: progress does not prolong a sign-in.
		if existing := m.sessions[existingID]; existing != nil && !isTerminalSignIn(existing.State) && now.Sub(existing.StartedAt) < m.timeout {
			m.mu.Unlock()
			// The landing page follows the first UUID in this message, so the target's stays out of it.
			return nil, syserr.Conflict(syserr.SignInRunning, "A "+harness+" sign-in is running: "+existingID)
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
	m.active[slot] = id
	m.mu.Unlock()

	frame := protocol.BuildSignIn(id, harness, renew)
	var sent, incapable bool
	if renew {
		sent, incapable = m.registry.SendToCapable(targetID, frame, protocol.RenewsSignIn)
	} else {
		sent = m.registry.SendToServing(targetID, frame, false)
	}
	if !sent {
		m.mu.Lock()
		delete(m.sessions, id)
		m.release(v)
		m.mu.Unlock()
		if incapable {
			// No UUID in this message either.
			return nil, syserr.Conflict(syserr.RunnerCannotRenew,
				"This target's runner cannot renew a sign-in: the target's runner must be upgraded first")
		}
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
		m.release(v)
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
	if isTerminalSignIn(v.State) {
		m.release(v)
	}
}

func (m *SignInManager) OnTargetDisconnected(targetID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for slot, id := range m.active {
		if slot.targetID != targetID {
			continue
		}
		if v := m.sessions[id]; v != nil && !isTerminalSignIn(v.State) {
			v.State = "FAILED"
			d := "target runner disconnected"
			v.Detail = &d
			v.UpdatedAt = time.Now().UTC()
		}
		delete(m.active, slot)
	}
}

// release frees the slot v holds, unless a later sign-in has taken it. The caller holds mu.
func (m *SignInManager) release(v *SignInView) {
	if slot := (signInSlot{v.TargetID, v.Harness}); m.active[slot] == v.SignInID {
		delete(m.active, slot)
	}
}

// ResetInMemory clears all sign-in sessions (used by tests).
func (m *SignInManager) ResetInMemory() {
	m.mu.Lock()
	m.sessions = map[string]*SignInView{}
	m.active = map[signInSlot]string{}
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
