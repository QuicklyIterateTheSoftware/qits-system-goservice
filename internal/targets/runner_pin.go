package targets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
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
	if err := s.requireInRegistry(ctx, s.pins, image, "runner", CodeRunnerImageNotInRegistry); err != nil {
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

// SetImageTags wires qits-artifacts. Without it no runner or mirror image is pinned: a set answers 503, as
// when qits-artifacts cannot be reached.
func (s *Service) SetImageTags(t ImageTags) { s.imageTags = t }

// Refusal codes of a runner image the registry was asked about (qits-4786).
const (
	CodeRunnerImageNotInRegistry = "RUNNER_IMAGE_NOT_IN_REGISTRY"
	CodeRegistryUnavailable      = "REGISTRY_UNAVAILABLE"
)

// requireInRegistry refuses an image qits-artifacts does not hold (422), and one nobody could check
// (503): a pin to a tag that is not there would drain the target's runner for an upgrade it can
// never pull, or leave its node without a new mirror (qits-5049). Nothing is stored and no runner is
// told anything either way. what is whose image it is, code the refusal of one that is not held.
func (s *Service) requireInRegistry(ctx context.Context, pins *runner.Pins, image, what, code string) error {
	repository, tag, err := pins.Coordinates(image)
	if err != nil {
		return syserr.BadRequest(err.Error())
	}
	if s.imageTags == nil {
		return syserr.ServiceUnavailable(CodeRegistryUnavailable,
			image+" is not pinned: the registry could not be checked, no qits-artifacts is configured")
	}
	held, err := s.imageTags.HasImageTag(ctx, repository, tag)
	if err != nil {
		s.log.Warn("qits-artifacts could not say whether the registry holds a "+what+" image", "image", image, "error", err)
		return syserr.ServiceUnavailable(CodeRegistryUnavailable,
			image+" is not pinned: the registry could not be checked, qits-artifacts did not answer ("+err.Error()+")")
	}
	if !held {
		return syserr.New(http.StatusUnprocessableEntity, code,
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
// Hello. Nothing is sent to a target with no greeted runner: its next Hello applies the pin.
//
//   - The pin moved off the version the runner runs. A runner that pulls before it drains
//     (pullsBeforeDrain, qits-4786) and still serves is told to Upgrade and keeps serving: its
//     rollover is pending, and it is drained only at its UpgradeReady. Any other runner, and one
//     already draining, is drained (Ack slots=0) and told to Upgrade, as OnHello answers a Hello
//     against a moved pin. A move to a third version while one is pending re-targets it.
//   - The pin is back at the version the runner runs while a rollover is pending, draining or
//     not: the runner is told to Upgrade to its own version, which a new runner takes as the
//     rollover called off and an old one logs as "already is"; a draining runner serves again.
func (s *Service) applyRunnerPin(ctx context.Context, t store.Target) {
	sess := s.registry.AnyGreeted(t.ID)
	if sess == nil {
		return
	}
	connID := sess.Sender.ID()
	pending, draining, pullsFirst, ok := s.registry.Rollover(connID)
	if !ok {
		return
	}
	pin := s.RunnerPin(t)
	if upgradingTo := pin.UpgradeFrom(sess.RunnerVersion); upgradingTo != "" {
		if pullsFirst && !draining {
			s.registry.SetPendingUpgrade(connID, upgradingTo)
			_ = sess.Sender.Send(protocol.BuildUpgrade(upgradingTo, pin.Image, ""))
			s.log.Info("told a connected runner to upgrade; it serves until it has pulled the image: its target's runner pin moved",
				"targetId", t.ID, "from", sess.RunnerVersion, "to", upgradingTo, "previouslyPending", pending)
			return
		}
		if !draining || pending != upgradingTo {
			s.registry.MarkDraining(connID, upgradingTo)
		}
		s.sendAckTo(ctx, t, sess, nil, true)
		_ = sess.Sender.Send(protocol.BuildUpgrade(upgradingTo, pin.Image, ""))
		s.log.Info("told a connected runner to upgrade: its target's runner pin moved",
			"targetId", t.ID, "from", sess.RunnerVersion, "to", upgradingTo)
		s.RequestPass()
		return
	}
	if pending != "" && sess.RunnerVersion != "" {
		_ = sess.Sender.Send(protocol.BuildUpgrade(sess.RunnerVersion, pin.Image, ""))
		s.registry.SetPendingUpgrade(connID, "")
		s.log.Info(fmt.Sprintf("Target %s (%s): called the rollover to %s off: the pin is back at %s",
			t.Name, t.ID, pending, sess.RunnerVersion))
	}
	if draining && s.registry.MarkServing(connID) {
		s.sendAckTo(ctx, t, sess, nil, false)
		s.log.Info("a draining runner serves again: its target's runner pin moved back to its version",
			"targetId", t.ID, "version", sess.RunnerVersion)
		s.RequestPass()
	}
}

// OnUpgradeReady handles a runner's UpgradeReady (qits-4786): it pulled the version it names and
// drains now. For the session's pending rollover it is drained (Ack slots=0) and its work goes
// elsewhere; a stale version while another is pending gets the pending Upgrade again; anything
// else is logged and ignored.
func (s *Service) OnUpgradeReady(ctx context.Context, targetID, connID string, ready protocol.UpgradeReady) {
	version := strOrEmpty(ready.Version)
	pending, draining, _, ok := s.registry.Rollover(connID)
	sess := s.registry.Session(connID)
	if !ok || sess == nil {
		return
	}
	switch {
	case pending == "":
		s.log.Info("ignored a runner's upgradeReady: no rollover is pending", "targetId", targetID, "version", version)
	case version == pending:
		if draining {
			s.log.Info("a runner said upgradeReady again for the rollover it drains for", "targetId", targetID, "version", version)
			return
		}
		t, err := s.q.GetTarget(ctx, targetID)
		if err != nil {
			s.log.Warn("could not read the target of a runner's upgradeReady", "targetId", targetID, "error", err)
			return
		}
		s.registry.MarkDraining(connID, version)
		s.sendAckTo(ctx, t, sess, nil, true)
		s.log.Info("a runner pulled its new image and drains now", "targetId", targetID,
			"from", sess.RunnerVersion, "to", version)
		s.RequestPass()
	default:
		s.log.Info("ignored a runner's upgradeReady for another version than its pending rollover",
			"targetId", targetID, "version", version, "pending", pending)
		t, err := s.q.GetTarget(ctx, targetID)
		if err != nil {
			return
		}
		if pin := s.RunnerPin(t); pin.Version == pending {
			_ = sess.Sender.Send(protocol.BuildUpgrade(pending, pin.Image, ""))
		}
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
			if pin := s.RunnerPin(t); pin.Source == apigen.TargetRunnerPinSourceTarget.String() {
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
