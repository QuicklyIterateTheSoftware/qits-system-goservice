package targets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// The per-target runner pin (qits-4294). A target may carry its own runner image, a tag of the
// service pin's repository; without one it takes the service pin from Dockerfile.pins, which
// qits-maintenance keeps bumping. The target's effective pin is what its Hello is held to (Upgrade
// and the draining Ack when its runner runs another version), what its install script installs and
// what its view reports. So a runner build is trialled on one target by setting its image, and
// rolled back by clearing it.
//
// A change is applied to a connected runner at once, the way a Hello against a moved pin is
// answered: a runner that now runs another version than its pin is drained (Ack slots=0) and told
// to Upgrade; a draining runner whose pin moved back to the version it runs is taken back into
// serving and re-Acked with its slots. A target with no connected runner takes it at its next Hello.

// Audit operations of the runner image doors.
const (
	AuditRunnerImageSet   = "RUNNER_IMAGE_SET"
	AuditRunnerImageClear = "RUNNER_IMAGE_CLEAR"
)

// RunnerPin is the runner version and image t's runner is held to: its own runner image when it has
// one, else the service pin. Every per-target read of the pin goes through it.
func (s *Service) RunnerPin(t store.Target) runner.Pin {
	return s.pins.ForTarget(t.RunnerImage)
}

// SetRunnerImage pins targetID's runner to image, a full reference of the service pin's repository
// (400 otherwise), and applies it to a connected runner at once. 404 for no such target.
func (s *Service) SetRunnerImage(ctx context.Context, targetID, image string, op Operator) (TargetView, error) {
	if err := RequireTargetID(targetID); err != nil {
		return TargetView{}, err
	}
	image = strings.TrimSpace(image)
	if _, err := s.pins.ParseImage(image); err != nil {
		return TargetView{}, err
	}
	if err := s.requireInRegistry(ctx, image); err != nil {
		return TargetView{}, err
	}
	return s.updateRunnerImage(ctx, targetID, &image, op)
}

// ImageTags answers whether the registry holds a tag of an image (qits-4786); *peers.ArtifactsClient
// in production. repository is the image's repository without the registry host,
// qits/qits-system-runner-go.
type ImageTags interface {
	HasImageTag(ctx context.Context, repository, tag string) (bool, error)
}

// SetImageTags wires qits-artifacts. Without it no runner image is pinned: a set answers 503, as
// when qits-artifacts cannot be reached.
func (s *Service) SetImageTags(t ImageTags) { s.imageTags = t }

// Refusal codes of a runner image the registry was asked about (qits-4786).
const (
	CodeRunnerImageNotInRegistry = "RUNNER_IMAGE_NOT_IN_REGISTRY"
	CodeRegistryUnavailable      = "REGISTRY_UNAVAILABLE"
)

// requireInRegistry refuses an image qits-artifacts does not hold (422), and one nobody could check
// (503): a pin to a tag that is not there would drain the target's runner for an upgrade it can
// never pull. Nothing is stored and no runner is told anything either way.
func (s *Service) requireInRegistry(ctx context.Context, image string) error {
	repository, tag, err := s.pins.Coordinates(image)
	if err != nil {
		return syserr.BadRequest(err.Error())
	}
	if s.imageTags == nil {
		return syserr.ServiceUnavailable(CodeRegistryUnavailable,
			image+" is not pinned: the registry could not be checked, no qits-artifacts is configured")
	}
	held, err := s.imageTags.HasImageTag(ctx, repository, tag)
	if err != nil {
		s.log.Warn("qits-artifacts could not say whether the registry holds a runner image", "image", image, "error", err)
		return syserr.ServiceUnavailable(CodeRegistryUnavailable,
			image+" is not pinned: the registry could not be checked, qits-artifacts did not answer ("+err.Error()+")")
	}
	if !held {
		return syserr.New(http.StatusUnprocessableEntity, CodeRunnerImageNotInRegistry,
			fmt.Sprintf("%s is not in the registry: qits-artifacts has no tag %s of %s", image, tag, repository))
	}
	return nil
}

// ClearRunnerImage drops targetID's own runner image, so its runner rolls back to the service pin;
// a no-op (still audited) when it holds none. 404 for no such target.
func (s *Service) ClearRunnerImage(ctx context.Context, targetID string, op Operator) (TargetView, error) {
	if err := RequireTargetID(targetID); err != nil {
		return TargetView{}, err
	}
	return s.updateRunnerImage(ctx, targetID, nil, op)
}

func (s *Service) updateRunnerImage(ctx context.Context, targetID string, image *string, op Operator) (TargetView, error) {
	var before, after store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return gerr
		}
		before = t
		var uerr error
		after, uerr = q.UpdateTargetRunnerImage(ctx, store.UpdateTargetRunnerImageParams{ID: targetID, RunnerImage: image})
		return uerr
	})
	if err != nil {
		return TargetView{}, err
	}
	pin := s.RunnerPin(after)
	prev := strOrEmpty(before.RunnerImage)
	tid := targetID
	args := map[string]any{"runnerImage": strOrNil(prev), "pin": pin.Image}
	if image != nil {
		args["runnerImage"] = *image
		args["previous"] = strOrNil(prev)
		s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditRunnerImageSet, nil, args, "SET",
			"runner pinned to "+pin.Image)
		s.log.Info(fmt.Sprintf("Target %s (%s)'s runner is pinned to %s by %s (was %s)",
			after.Name, targetID, pin.Image, op.Actor, orWord(prev, "the service pin")))
	} else {
		outcome, detail := "NOOP", "no runner image of its own; the service pin "+pin.Image
		if prev != "" {
			outcome, detail = "CLEARED", "runner image "+prev+" cleared; back to the service pin "+pin.Image
		}
		s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditRunnerImageClear, nil, args, outcome, detail)
		if prev != "" {
			s.log.Info(fmt.Sprintf("Target %s (%s)'s runner image %s is cleared by %s; back to the service pin %s",
				after.Name, targetID, prev, op.Actor, pin.Image))
		}
	}
	s.applyRunnerPin(ctx, after)
	return s.GetTargetView(ctx, targetID)
}

// applyRunnerPin holds t's connected runner to t's effective pin now, rather than at its next
// Hello: a runner on another version is drained and told to Upgrade, exactly as OnHello answers a
// Hello against a moved pin; a draining runner whose pin moved back to the version it runs serves
// again. Nothing is sent to a target with no greeted runner: its next Hello applies the pin.
func (s *Service) applyRunnerPin(ctx context.Context, t store.Target) {
	sess := s.registry.AnyGreeted(t.ID)
	if sess == nil {
		return
	}
	pin := s.RunnerPin(t)
	if upgradingTo := pin.UpgradeFrom(sess.RunnerVersion); upgradingTo != "" {
		if !sess.Draining || sess.UpgradingTo != upgradingTo {
			s.registry.MarkDraining(sess.Sender.ID(), upgradingTo)
		}
		s.sendAckTo(ctx, t, sess, nil, true)
		_ = sess.Sender.Send(protocol.BuildUpgrade(upgradingTo, pin.Image, ""))
		s.log.Info("told a connected runner to upgrade: its target's runner pin moved",
			"targetId", t.ID, "from", sess.RunnerVersion, "to", upgradingTo)
		s.RequestPass()
		return
	}
	if sess.Draining && s.registry.MarkServing(sess.Sender.ID()) {
		s.sendAckTo(ctx, t, sess, nil, false)
		s.log.Info("a draining runner serves again: its target's runner pin moved back to its version",
			"targetId", t.ID, "version", sess.RunnerVersion)
		s.RequestPass()
	}
}

// InstallScriptFor renders install.sh for the caller whose registration token's subject is
// subject: with its target's effective pin when the subject is a target's pending registration
// token, else with the service pin (an operator fetching the script by hand).
func (s *Service) InstallScriptFor(ctx context.Context, subject string) (string, error) {
	if strings.TrimSpace(subject) != "" {
		sub := subject
		t, err := s.q.GetTargetByRegistrationSubject(ctx, &sub)
		switch {
		case err == nil:
			// The target's full image: it may be a tag of the Go runner's repository, not the
			// service pin's.
			if pin := s.RunnerPin(t); pin.Source == runner.PinSourceTarget {
				return s.install.ScriptForImage(pin.Image)
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return "", err
		}
	}
	return s.install.Script()
}

func orWord(v, word string) string {
	if v == "" {
		return word
	}
	return v
}
