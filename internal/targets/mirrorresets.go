package targets

import (
	"context"
	"encoding/json"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// How far a node mirror's reset is (qits-5511). The runner says it in its
// nodeMirror health check, which is kept as the target's health: the
// generations it applied, and what one that is not done waits for.

// ResetLookInterval is how often a target whose reset is not known to be done is asked for its health.
const ResetLookInterval = 30 * time.Second

func mirrorResetsOf(t store.Target) map[string]TargetMirrorResetView {
	said := mirrorSaid(t)
	out := map[string]TargetMirrorResetView{
		"git":       {Generation: t.NodeMirrorGitResetGeneration, RequestedAt: t.NodeMirrorGitResetAt},
		"artifacts": {Generation: t.NodeMirrorArtifactsResetGeneration, RequestedAt: t.NodeMirrorArtifactsResetAt},
		"images":    {Generation: t.NodeMirrorImagesResetGeneration, RequestedAt: t.NodeMirrorImagesResetAt},
	}
	for option, v := range out {
		if applied, there := said.Resets[option]; there {
			v.Applied = &applied
			if why := said.ResetWaits[option]; why != "" && applied < v.Generation {
				v.Waits = why
			}
			out[option] = v
		}
	}
	return out
}

// mirrorSaid is what the target's last health check said of the resets.
func mirrorSaid(t store.Target) protocol.NodeMirrorData {
	var rep protocol.HealthReport
	if json.Unmarshal(t.Health, &rep) == nil {
		for _, c := range rep.Checks {
			if c.Name == protocol.NodeMirrorCheck && c.NodeMirror != nil {
				return *c.NodeMirror
			}
		}
	}
	return protocol.NodeMirrorData{}
}

// resetOpen reports whether a reset of t was asked for that no health check
// has shown as done. A runner that names no generations is asked once.
func resetOpen(t store.Target) bool {
	for _, r := range mirrorResetsOf(t) {
		if r.RequestedAt == nil {
			continue
		}
		if t.LastHealthCheckAt == nil || t.LastHealthCheckAt.Before(*r.RequestedAt) || r.Applied != nil && *r.Applied < r.Generation {
			return true
		}
	}
	return false
}

// ResetTick asks the runners with a reset that is not done for their health,
// so that a target says soon what its reset waits for, and that it is done.
func (s *Service) ResetTick(ctx context.Context) {
	for _, id := range s.registry.ConnectedTargetIDs() {
		if t, err := s.getTarget(ctx, id); err == nil && resetOpen(t) {
			_, _ = s.TriggerHealthCheck(ctx, id)
		}
	}
}
