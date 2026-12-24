package targets_test

import (
	"reflect"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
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
	cfg.Targets.RunnerImage = runner.GoImageRepository
	return runner.NewPins(cfg)
}

// noMirrors are node mirror pins without a service pin, which add nothing.
var noMirrors = runner.NewMirrorPins(config.Config{})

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
		// A stored pin to the archived Java runner's image (qits-4294) no longer parses either.
		{Name: "java", RunnerImage: sp("registry.qits.wohlben.eu/qits/qits-system-runner:2026.1222.100000")},
	}
	got := targets.BuildRunnerImagePins(pinsFor(svc), noMirrors, rows, now, nil)
	want := targets.RunnerImagePins{GeneratedAt: now, Pins: []targets.RunnerImagePin{
		{Image: "qits/qits-system-runner", Version: "2026.1222.100000", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: apigen.RunnerImagePinTargetReasonRunning}}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.100000", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: apigen.RunnerImagePinTargetReasonRunning}}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.191349", Targets: []targets.RunnerImagePinTarget{{Name: "qits-laptop", Reason: apigen.RunnerImagePinTargetReasonPinned}}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.203357", Targets: []targets.RunnerImagePinTarget{{Name: "ws-proof", Reason: apigen.RunnerImagePinTargetReasonPinned}}},
		{Image: "qits/qits-system-runner-go", Version: svc, Service: new(true), Targets: []targets.RunnerImagePinTarget{
			{Name: "java", Reason: apigen.RunnerImagePinTargetReasonPinned}, {Name: "lab", Reason: apigen.RunnerImagePinTargetReasonPinned}, {Name: "lab", Reason: apigen.RunnerImagePinTargetReasonRunning}, {Name: "odd", Reason: apigen.RunnerImagePinTargetReasonPinned},
		}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pins =\n%+v\nwant\n%+v", got, want)
	}
}

// A runner on its own pin's version is kept under that pin's repository only.
func TestRunnerImagePinsRunningItsPin(t *testing.T) {
	got := targets.BuildRunnerImagePins(pinsFor("2026.1222.221317"), noMirrors, []store.Target{
		{Name: "ws-proof", RunnerImage: sp("registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.203357"), RunnerVersion: sp("2026.1222.203357")},
	}, time.Now(), nil)
	want := []targets.RunnerImagePin{
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.203357", Targets: []targets.RunnerImagePinTarget{
			{Name: "ws-proof", Reason: apigen.RunnerImagePinTargetReasonPinned}, {Name: "ws-proof", Reason: apigen.RunnerImagePinTargetReasonRunning},
		}},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.221317", Service: new(true), Targets: []targets.RunnerImagePinTarget{}},
	}
	if !reflect.DeepEqual(got.Pins, want) {
		t.Fatalf("pins = %+v", got.Pins)
	}
}

// Without a service pin and a target without pin or version, nothing is kept and nothing fails.
// With the service pin on the Go runner (qits-4816) the kept service image is the Go one; a target
// that still runs a version of the archived Java runner (qits-4294) keeps it under both names.
func TestRunnerImagePinsOfAGoServicePin(t *testing.T) {
	var cfg config.Config
	cfg.Targets.RunnerPin, cfg.Targets.RunnerImage = "2026.1223.24632", runner.GoImageRepository
	cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
	got := targets.BuildRunnerImagePins(runner.NewPins(cfg), noMirrors, []store.Target{
		{Name: "new", RunnerVersion: sp("2026.1223.24632")},
		{Name: "workstation", RunnerVersion: sp("2026.1222.232112")},
	}, time.Now(), nil)
	running := []targets.RunnerImagePinTarget{{Name: "workstation", Reason: apigen.RunnerImagePinTargetReasonRunning}}
	want := []targets.RunnerImagePin{
		{Image: "qits/qits-system-runner", Version: "2026.1222.232112", Targets: running},
		{Image: "qits/qits-system-runner-go", Version: "2026.1222.232112", Targets: running},
		{Image: "qits/qits-system-runner-go", Version: "2026.1223.24632", Service: new(true), Targets: []targets.RunnerImagePinTarget{
			{Name: "new", Reason: apigen.RunnerImagePinTargetReasonPinned}, {Name: "new", Reason: apigen.RunnerImagePinTargetReasonRunning}, {Name: "workstation", Reason: apigen.RunnerImagePinTargetReasonPinned},
		}},
	}
	if !reflect.DeepEqual(got.Pins, want) {
		t.Fatalf("pins = %+v", got.Pins)
	}
}

func TestRunnerImagePinsNothingPinned(t *testing.T) {
	got := targets.BuildRunnerImagePins(pinsFor(""), noMirrors, []store.Target{{Name: "fresh"}}, time.Now(), nil)
	if len(got.Pins) != 0 || got.Pins == nil {
		t.Fatalf("pins = %#v, want an empty list", got.Pins)
	}
}

// The node mirror's images are listed as the runner's are (qits-5049): the service pin and every
// target's own, under their own names, beside the runner's entries, which stay as they are.
func TestRunnerImagePinsListTheNodeMirrorsImages(t *testing.T) {
	mirrorsAt := func(image, version string) *runner.Pins {
		var cfg config.Config
		cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
		cfg.Targets.MirrorNodeImage, cfg.Targets.MirrorNodeImageVersion = image, version
		return runner.NewMirrorPins(cfg)
	}
	pinned := func(names ...string) []targets.RunnerImagePinTarget {
		out := []targets.RunnerImagePinTarget{}
		for _, n := range names {
			out = append(out, targets.RunnerImagePinTarget{Name: n, Reason: apigen.RunnerImagePinTargetReasonPinned})
		}
		return out
	}
	rows := []store.Target{
		{Name: "qits-laptop", NodeMirrorImage: sp("registry.qits.wohlben.eu/qits/qits-mirror-node-go:2026.1224.7")},
		{Name: "ws-proof", NodeMirrorImage: sp("registry.qits.wohlben.eu/qits/qits-mirror-node:2026.1223.1")},
		{Name: "workstation"},
		// One that no longer parses falls back to the service pin, as the Ack does.
		{Name: "odd", NodeMirrorImage: sp("ghcr.io/x/y@sha256:abc")},
	}
	runnerEntry := targets.RunnerImagePin{Image: "qits/qits-system-runner-go", Version: "2026.1222.221317", Service: new(true),
		Targets: pinned("odd", "qits-laptop", "workstation", "ws-proof")}
	want := []targets.RunnerImagePin{
		{Image: "qits/qits-mirror-node", Version: "2026.1223.1", Targets: pinned("ws-proof")},
		{Image: "qits/qits-mirror-node", Version: "2026.1224.33746", Service: new(true), Targets: pinned("odd", "workstation")},
		{Image: "qits/qits-mirror-node-go", Version: "2026.1224.7", Targets: pinned("qits-laptop")},
		runnerEntry,
	}
	got := targets.BuildRunnerImagePins(pinsFor("2026.1222.221317"), mirrorsAt("qits/qits-mirror-node", "2026.1224.33746"), rows, time.Now(), nil)
	if !reflect.DeepEqual(got.Pins, want) {
		t.Fatalf("pins =\n%+v\nwant\n%+v", got.Pins, want)
	}
	// An overriding name the readers would refuse, and with it the whole answer, is left out.
	got = targets.BuildRunnerImagePins(pinsFor("2026.1222.221317"), mirrorsAt("ghcr.io/qits/mirror", "1"), []store.Target{{Name: "workstation"}}, time.Now(), nil)
	runnerEntry.Targets = pinned("workstation")
	if want := []targets.RunnerImagePin{runnerEntry}; !reflect.DeepEqual(got.Pins, want) {
		t.Fatalf("pins = %+v, want %+v", got.Pins, want)
	}
}
