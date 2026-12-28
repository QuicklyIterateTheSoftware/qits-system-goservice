package targets

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// The per-target node mirror pin (qits-5049), after the runner's (runner_pin.go). A target may carry
// its own mirror image, a tag of the Go mirror's repository; without one, or with one stored for the
// Java mirror, it takes the service pin, MIRROR_NODE in Dockerfile.pins. So a mirror is tried on one
// target by setting its image, and taken back by clearing it.
//
// The effective pin is the nodeMirror.image of the target's Ack and nothing else: no lease is
// drained and no runner upgrades. A change sends a connected runner a new Ack at once. The runner
// compares the container it would make with the one that runs, so it replaces its mirror once, and an
// Ack that names the image that runs changes nothing. A target without a connected runner takes the
// image with the Ack of its next Hello.

// Audit operations of the node mirror image doors.
const (
	AuditMirrorImageSet   = "MIRROR_IMAGE_SET"
	AuditMirrorImageClear = "MIRROR_IMAGE_CLEAR"
)

// CodeMirrorImageNotInRegistry refuses a node mirror image whose tag the registry does not hold.
const CodeMirrorImageNotInRegistry = "MIRROR_IMAGE_NOT_IN_REGISTRY"

// MirrorPin is the image t's node mirror runs: its own when it has one, else the service pin.
func (s *Service) MirrorPin(t store.Target) runner.Pin {
	return s.mirrorPins.ForTarget(t.NodeMirrorImage)
}

// SetMirrorImage pins targetID's node mirror to image, a full reference of the mirror's repository on
// the service pin's registry (400 otherwise) that the registry holds (422), and sends it to a
// connected runner at once. 404 for no such target.
func (s *Service) SetMirrorImage(ctx context.Context, targetID, image string, op Operator) (TargetView, error) {
	if err := RequireTargetID(targetID); err != nil {
		return TargetView{}, err
	}
	image = strings.TrimSpace(image)
	if _, err := s.mirrorPins.ParseImage(image); err != nil {
		return TargetView{}, err
	}
	if err := s.requireInRegistry(ctx, s.mirrorPins, image, "node mirror", CodeMirrorImageNotInRegistry); err != nil {
		return TargetView{}, err
	}
	return s.updateMirrorImage(ctx, targetID, &image, op)
}

// ClearMirrorImage drops targetID's own node mirror image, so its mirror returns to the service pin;
// a no-op (still audited) when it holds none. 404 for no such target.
func (s *Service) ClearMirrorImage(ctx context.Context, targetID string, op Operator) (TargetView, error) {
	if err := RequireTargetID(targetID); err != nil {
		return TargetView{}, err
	}
	return s.updateMirrorImage(ctx, targetID, nil, op)
}

func (s *Service) updateMirrorImage(ctx context.Context, targetID string, image *string, op Operator) (TargetView, error) {
	var before, after store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		var qerr error
		if before, qerr = q.GetTargetForUpdate(ctx, targetID); qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return qerr
		}
		after, qerr = q.UpdateTargetNodeMirrorImage(ctx, store.UpdateTargetNodeMirrorImageParams{ID: targetID, NodeMirrorImage: image})
		return qerr
	})
	if err != nil {
		return TargetView{}, err
	}
	pin := s.MirrorPin(after)
	prev := strOrEmpty(before.NodeMirrorImage)
	args := map[string]any{"nodeMirrorImage": strOrNil(prev), "pin": pin.Image}
	if image != nil {
		args["nodeMirrorImage"] = *image
		args["previous"] = strOrNil(prev)
		s.RecordAudit(ctx, op.Actor, op.Roles, &targetID, nil, AuditMirrorImageSet, nil, args, "SET",
			"node mirror pinned to "+pin.Image)
		s.log.Info(fmt.Sprintf("Target %s's node mirror is pinned to %s by %s (was %s)",
			after.Name, pin.Image, op.Actor, orWord(prev, "the service pin")))
	} else {
		outcome, detail := "NOOP", "no node mirror image of its own; the service pin "+pin.Image
		if prev != "" {
			outcome, detail = "CLEARED", "node mirror image "+prev+" cleared; back to the service pin "+pin.Image
		}
		s.RecordAudit(ctx, op.Actor, op.Roles, &targetID, nil, AuditMirrorImageClear, nil, args, outcome, detail)
		if prev != "" {
			s.log.Info(fmt.Sprintf("Target %s's node mirror image %s is cleared by %s; back to the service pin %s",
				after.Name, prev, op.Actor, pin.Image))
		}
	}
	s.SendAck(ctx, targetID)
	return s.GetTargetView(ctx, targetID)
}
