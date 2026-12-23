package targets

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The runner image pins the registry gc must keep (qits-4786, GET /system/api/pins). qits-artifacts
// deletes the tags nothing keeps, and a runner whose image is gone can neither be reinstalled nor
// roll back to it, so every runner image a target is held to or last ran is named here: the
// orchestrator's registry gc keeps each tag it lists.

// Why a runner image tag is kept for a target.
const (
	// PinReasonPinned: it is the target's effective pin (its own runner image, else the service pin).
	PinReasonPinned = "PINNED"
	// PinReasonRunning: it is the version the target's runner last reported.
	PinReasonRunning = "RUNNING"
)

// RunnerImagePins is the answer of GET /system/api/pins.
type RunnerImagePins struct {
	GeneratedAt time.Time        `json:"generatedAt"`
	Pins        []RunnerImagePin `json:"pins"`
}

// RunnerImagePin is one image tag to keep: image is <repo>/<image> without the registry host,
// version its tag. Service marks the service pin itself.
type RunnerImagePin struct {
	Image   string                 `json:"image"`
	Version string                 `json:"version"`
	Targets []RunnerImagePinTarget `json:"targets"`
	Service bool                   `json:"service,omitempty"`
}

// RunnerImagePinTarget is one target that keeps a tag, and why.
type RunnerImagePinTarget struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// RunnerImagePins answers every runner image tag a stored target is held to or last ran, and the
// service pin.
func (s *Service) RunnerImagePins(ctx context.Context) (RunnerImagePins, error) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return RunnerImagePins{}, err
	}
	return BuildRunnerImagePins(s.pins, rows, time.Now().UTC(), s.log), nil
}

// BuildRunnerImagePins builds the answer of GET /system/api/pins from every stored target, whatever
// its connection or quarantine:
//
//   - its effective pin (Pins.ForTarget) as PINNED;
//   - its runner's last reported version as RUNNING. A runner reports no repository, so a version
//     equal to the effective pin's is kept under that pin's repository and any other under the Go
//     and the archived Java runner's repositories (runner.KeptRepositories): an extra keep costs a tag, a missed one deletes a running image.
//
// The service pin is always listed, marked service. A target without a version and a pin adds
// nothing; a pin whose image does not parse is logged and skipped, never failing the answer.
// Entries are sorted by image then version, their targets by name then reason.
func BuildRunnerImagePins(pins *runner.Pins, rows []store.Target, now time.Time, log *slog.Logger) RunnerImagePins {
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
			e = &entry{pin: RunnerImagePin{Image: image, Version: version}, targets: map[RunnerImagePinTarget]bool{}}
			entries[k] = e
		}
		return e
	}
	keep := func(image, version, target, reason string) {
		at(image, version).targets[RunnerImagePinTarget{Name: target, Reason: reason}] = true
	}

	if service := pins.Image(); service != "" {
		if repo, tag, err := pins.Coordinates(service); err == nil {
			at(repo, tag).pin.Service = true
		} else {
			log.Warn("the service runner pin is not an image the registry gc can keep", "image", service, "error", err)
		}
	}
	for _, t := range rows {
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
			return p.Targets[i].Reason < p.Targets[j].Reason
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
