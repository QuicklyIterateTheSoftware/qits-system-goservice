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

// lateWait is how long an answer that somebody still wants may come after its call has ended.
const lateWait = 10 * time.Minute

func newInflight[T any](registry *Registry) inflight[T] {
	return inflight[T]{registry: registry, pending: map[string]chan T{}}
}

// call sends the frame made for a new request id to the target's serving runner, a draining one
// too, and waits for its answer: late is the error once wait is over. An answer that comes within
// lateWait after that goes to answered, unless that is nil.
func (c *inflight[T]) call(ctx context.Context, targetID string, frame func(requestID string) map[string]any, wait time.Duration, late func() error, answered func(T)) (none T, _ error) {
	reqID := ids.New().String()
	ch := make(chan T, 1)
	c.mu.Lock()
	c.pending[reqID] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
	}
	kept := false
	defer func() {
		if !kept {
			forget()
		}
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
		if answered != nil {
			kept = true
			go func() {
				defer forget()
				select {
				case res := <-ch:
					answered(res)
				case <-time.After(lateWait):
				}
			}()
		}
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
	}, nil)
}

func (m *HealthManager) Complete(rep protocol.HealthReport) bool {
	return m.complete(rep.RequestID, rep)
}

// --- DockerManager (in-flight docker RPCs to remote runners) ---

type DockerManager struct {
	inflight[protocol.DockerResult]
	timeout time.Duration
	// NodeModeWait is how long the relay waits for a TUNNEL_PAUSE or USE_OFF; a test shortens it.
	NodeModeWait time.Duration
}

func NewDockerManager(registry *Registry, timeout time.Duration) *DockerManager {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &DockerManager{inflight: newInflight[protocol.DockerResult](registry), timeout: timeout, NodeModeWait: NodeModeWait}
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
	// NodeModeWait covers TUNNEL_PAUSE and USE_OFF (nodes-15): a helper on the machine (runner: 120 s). The runner begins no
	// pause later than a minute after it was asked.
	NodeModeWait = 135 * time.Second
)

// OpWait is how long the relay waits for op's answer at least, beyond the manager's own timeout.
func OpWait(op string) time.Duration {
	switch op {
	case protocol.DockerOpDiskUsage, protocol.DockerOpVolumeSizes:
		return DiskUsageWait
	case protocol.DockerOpGCImages, protocol.DockerOpGCBuildCache:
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
	}, req.Late)
}

func (m *DockerManager) waitFor(req protocol.DockerRequest) time.Duration {
	if req.Op == protocol.DockerOpTunnelPause || req.Op == protocol.DockerOpUseOff {
		return m.NodeModeWait
	}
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
	}, nil)
}

func (m *ImageBuildManager) Complete(res protocol.ImageBuildResult) { m.complete(res.RequestID, res) }
