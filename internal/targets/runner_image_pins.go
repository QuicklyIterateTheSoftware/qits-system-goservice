package targets

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The runner image pins the registry gc must keep (qits-4786, GET /system/api/pins). qits-artifacts
// deletes the tags nothing keeps, and a runner whose image is gone can neither be reinstalled nor
// roll back to it, so every runner image a target is held to or last ran is named here: the
// orchestrator's registry gc keeps each tag it lists. The node mirror's images are listed the same way
// (qits-5049). qits-maintenance reads the list too: it counts the versions as deployed ones of the
// repository that publishes the image, for the pacts a provider is checked against.

// Why a runner image tag is kept for a target.
const (
	// PinReasonPinned: it is the target's effective pin (its own runner image, else the service pin).
	// So it is for the target's node mirror (its own mirror image, else the service pin).
	PinReasonPinned = "PINNED"
	// PinReasonRunning: it is the version the target's runner last reported.
	PinReasonRunning = "RUNNING"
)

// The shapes of the API, as docs/openapi.yml has them.
type (
	RunnerImagePins      = apigen.RunnerImagePins
	RunnerImagePin       = apigen.RunnerImagePin
	RunnerImagePinTarget = apigen.RunnerImagePinTarget
)

// RunnerImagePins answers every runner image tag a stored target is held to or last ran, every node
// mirror image tag one is held to, and both service pins.
func (s *Service) RunnerImagePins(ctx context.Context) (RunnerImagePins, error) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return RunnerImagePins{}, err
	}
	return BuildRunnerImagePins(s.pins, s.mirrorPins, rows, time.Now().UTC(), s.log), nil
}

// BuildRunnerImagePins builds the answer of GET /system/api/pins from every stored target, whatever
// its connection or quarantine:
//
//   - its effective pin (Pins.ForTarget) as PINNED;
//
//   - its runner's last reported version as RUNNING. A runner reports no repository, so a version
//     equal to the effective pin's is kept under that pin's repository and any other under the Go
//     and the archived Java runner's repositories (runner.KeptRepositories): an extra keep costs a tag, a missed one deletes a running image.
//
//   - its node mirror's effective pin as PINNED, whether or not a mirror is switched on for it: a
//     switch must find the image. No runner reports the version its mirror runs, so there is no
//     RUNNING for a mirror.
//
// Both service pins are always listed, marked service. A target without a version and a pin adds
// nothing; a pin whose image does not parse is logged and skipped, never failing the answer.
// Entries are sorted by image then version, their targets by name then reason.
func BuildRunnerImagePins(pins, mirrorPins *runner.Pins, rows []store.Target, now time.Time, log *slog.Logger) RunnerImagePins {
	if log == nil {
		log = slog.Default()
	}
	type key struct{ image, version string }
	type entry struct {
		pin     RunnerImagePin
		targets map[RunnerImagePinTarget]bool
	}
	entries := map[key]*entry{}
	at := func(image, version string) *entry {
		k := key{image, version}
		e := entries[k]
		if e == nil {
			e = &entry{pin: RunnerImagePin{Image: image, Version: version, Targets: nil}, targets: map[RunnerImagePinTarget]bool{}}
			entries[k] = e
		}
		return e
	}
	keep := func(image, version, target, reason string) {
		at(image, version).targets[RunnerImagePinTarget{Name: target, Reason: enum(apigen.ParseRunnerImagePinTargetReason, reason)}] = true
	}

	for what, p := range map[string]*runner.Pins{"runner": pins, "node mirror": mirrorPins} {
		service := p.Image()
		if service == "" {
			continue
		}
		if repo, tag, err := p.Coordinates(service); err == nil {
			at(repo, tag).pin.Service = trueOrNil(true)
		} else {
			log.Warn("the service "+what+" pin is not an image the registry gc can keep", "image", service, "error", err)
		}
	}
	for _, t := range rows {
		if mirror := mirrorPins.ForTarget(t.NodeMirrorImage).Image; mirror != "" {
			if repo, tag, err := mirrorPins.Coordinates(mirror); err != nil {
				log.Warn("a target's node mirror pin is not an image the registry gc can keep", "target", t.Name, "image", mirror, "error", err)
			} else {
				keep(repo, tag, t.Name, PinReasonPinned)
			}
		}
		pin := pins.ForTarget(t.RunnerImage)
		pinRepo := ""
		if pin.Image != "" {
			repo, tag, err := pins.Coordinates(pin.Image)
			if err != nil {
				log.Warn("a target's runner pin is not an image the registry gc can keep", "target", t.Name, "image", pin.Image, "error", err)
			} else {
				pinRepo = repo
				keep(repo, tag, t.Name, PinReasonPinned)
			}
		}
		running := strings.TrimSpace(strOrEmpty(t.RunnerVersion))
		if running == "" {
			continue
		}
		if pinRepo != "" && running == pin.Version {
			keep(pinRepo, running, t.Name, PinReasonRunning)
			continue
		}
		for _, repo := range runner.KeptRepositories() {
			keep(repo, running, t.Name, PinReasonRunning)
		}
	}

	out := RunnerImagePins{GeneratedAt: now, Pins: make([]RunnerImagePin, 0, len(entries))}
	for _, e := range entries {
		p := e.pin
		p.Targets = make([]RunnerImagePinTarget, 0, len(e.targets))
		for t := range e.targets {
			p.Targets = append(p.Targets, t)
		}
		sort.Slice(p.Targets, func(i, j int) bool {
			if p.Targets[i].Name != p.Targets[j].Name {
				return p.Targets[i].Name < p.Targets[j].Name
			}
			return p.Targets[i].Reason.String() < p.Targets[j].Reason.String()
		})
		out.Pins = append(out.Pins, p)
	}
	sort.Slice(out.Pins, func(i, j int) bool {
		if out.Pins[i].Image != out.Pins[j].Image {
			return out.Pins[i].Image < out.Pins[j].Image
		}
		return out.Pins[i].Version < out.Pins[j].Version
	})
	return out
}
