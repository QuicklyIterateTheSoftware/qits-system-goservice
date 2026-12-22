package targets_test

import (
	"reflect"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// GET /system/api/pins (qits-4786): every runner image tag a target is held to or last ran, and
// the service pin, so the registry gc keeps them.

func pinsFor(servicePin string) *runner.Pins {
	var cfg config.Config
	cfg.Targets.RunnerPin = servicePin
	cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
	cfg.Targets.RunnerImage = "qits/qits-system-runner"
	return runner.NewPins(cfg)
}

func sp(s string) *string { return &s }

func TestRunnerImagePins(t *testing.T) {
	const svc = "2026.1222.221317"
	now := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	rows := []store.Target{
		// Disconnected, pinned to a Go runner tag, never reported a version.
		{Name: "qits-laptop", RunnerImage: sp("registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.191349")},
		// Pinned to a Go tag but still running an older version: the version has no repository.
		{Name: "ws-proof", RunnerImage: sp("registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.203357"), RunnerVersion: sp("2026.1222.100000")},
		// On the service pin and running it.
		{Name: "lab", RunnerVersion: sp(svc)},
		// A stored pin that no longer parses falls back to the service pin, as ForTarget does.
		{Name: "odd", RunnerImage: sp("ghcr.io/x/y@sha256:abc")},
	}
	got := targets.BuildRunnerImagePins(pinsFor(svc), rows, now, nil)
	want := targets.RunnerImagePins{GeneratedAt: now, Pins: []targets.RunnerImagePin{
		{Image: "qits/qits-system-runner", Version: "2026.1222.100000", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: "RUNNING"}}},
		{Image: "qits/qits-system-runner", Version: svc, Service: true, Targets: []targets.RunnerImagePinTarget{
			{Name: "lab", Reason: "PINNED"}, {Name: "lab", Reason: "RUNNING"}, {Name: "odd", Reason: "PINNED"},
		}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.100000", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: "RUNNING"}}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.191349", Targets: []targets.RunnerImagePinTarget{{Name: "qits-laptop", Reason: "PINNED"}}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.203357", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: "PINNED"}}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pins =\n%+v\nwant\n%+v", got, want)
	}
}

// A runner on its own pin's version is kept under that pin's repository only.
func TestRunnerImagePinsRunningItsPin(t *testing.T) {
	got := targets.BuildRunnerImagePins(pinsFor("2026.1222.221317"), []store.Target{
		{Name: "ws-proof", RunnerImage: sp("registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.203357"), RunnerVersion: sp("2026.1222.203357")},
	}, time.Now(), nil)
	want := []targets.RunnerImagePin{
		{Image: "qits/qits-system-runner", Version: "2026.1222.221317", Service: true, Targets: []targets.RunnerImagePinTarget{}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.203357", Targets: []targets.RunnerImagePinTarget{
			{Name: "ws-proof", Reason: "PINNED"}, {Name: "ws-proof", Reason: "RUNNING"},
		}},
	}
	if !reflect.DeepEqual(got.Pins, want) {
		t.Fatalf("pins = %+v", got.Pins)
	}
}

// Without a service pin and a target without pin or version, nothing is kept and nothing fails.
func TestRunnerImagePinsNothingPinned(t *testing.T) {
	got := targets.BuildRunnerImagePins(pinsFor(""), []store.Target{{Name: "fresh"}}, time.Now(), nil)
	if len(got.Pins) != 0 || got.Pins == nil {
		t.Fatalf("pins = %#v, want an empty list", got.Pins)
	}
}
