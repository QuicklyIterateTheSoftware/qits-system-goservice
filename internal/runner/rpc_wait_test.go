package runner

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// qits-4262: the relay waits for a host cleanup op as long as the runner may prune (600 s) and a
// margin, and for DISK_USAGE / VOLUME_SIZES as long as the runner walks the volumes; every other
// op waits the manager's own timeout, an EXEC its timeoutSeconds.
func TestDockerRelayWaitsEachOpsDeadline(t *testing.T) {
	m := NewDockerManager(nil, 15*time.Second)
	sixty := 60
	for _, c := range []struct {
		req  protocol.DockerRequest
		want time.Duration
	}{
		{protocol.DockerRequest{Op: protocol.DockerOpGCImages}, 615 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpGCVolumes}, 615 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpTunnelPause}, 135 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpUseOff}, 135 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpGCBuildCache}, 615 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpDiskUsage}, 135 * time.Second},
		{protocol.DockerRequest{Op: protocol.DockerOpVolumeSizes}, 135 * time.Second},
		{protocol.DockerRequest{Op: "LIST_CONTAINERS"}, 15 * time.Second},
		{protocol.DockerRequest{Op: "EXEC", TimeoutSeconds: &sixty}, 65 * time.Second},
	} {
		if got := m.waitFor(c.req); got != c.want {
			t.Errorf("waitFor(%s) = %s, want %s", c.req.Op, got, c.want)
		}
	}
}
