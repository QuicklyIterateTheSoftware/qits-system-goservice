package runner

import (
	"slices"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

// The per-target node mirror pin (qits-5049).

func mirrorPinsFor(image, version, registry string) *Pins {
	var cfg config.Config
	cfg.Targets.MirrorNodeImage, cfg.Targets.MirrorNodeImageVersion, cfg.Targets.RunnerRegistry = image, version, registry
	return NewMirrorPins(cfg)
}

func TestMirrorPinIsTheTargetsOwnImageElseTheServicePin(t *testing.T) {
	const registry = "registry.qits.example.org"
	for _, service := range []string{JavaMirrorRepository, GoMirrorRepository} {
		p := mirrorPinsFor(service, "2026.1224.1", registry)
		want := Pin{Version: "2026.1224.1", Image: registry + "/" + service + ":2026.1224.1", Source: apigen.TargetRunnerPinSourceService.String()}
		blank, stale := " ", "registry.other.org/"+GoMirrorRepository+":1"
		for _, none := range []*string{nil, &blank, &stale} {
			if got := p.ForTarget(none); got != want {
				t.Errorf("ForTarget(%v) = %+v, want %+v", none, got, want)
			}
		}
		for _, own := range []string{JavaMirrorRepository, GoMirrorRepository} {
			ref := registry + "/" + own + ":2026.1225.2"
			if got := p.ForTarget(&ref); got != (Pin{Version: "2026.1225.2", Image: ref, Source: apigen.TargetRunnerPinSourceTarget.String()}) {
				t.Errorf("ForTarget(%s) = %+v", ref, got)
			}
		}
	}
	// Written as before qits-5049, whatever the settings look like.
	if got := mirrorPinsFor("/qits/mirror-node", "1.2.3", "").Image(); got != "qits/mirror-node:1.2.3" {
		t.Errorf("without registry = %q", got)
	}
	if got := mirrorPinsFor("/qits/mirror-node", "1.2.3", "registry.example.test/").Image(); got != "registry.example.test/qits/mirror-node:1.2.3" {
		t.Errorf("with registry = %q", got)
	}
}

func TestMirrorParseImageTakesOnlyATagOfAMirrorsRepository(t *testing.T) {
	const registry = "registry.qits.example.org"
	p := mirrorPinsFor(JavaMirrorRepository, "1", registry)
	want := "A target's nodeMirrorImage is " + registry + "/qits/qits-mirror-node:<tag> or " + registry + "/qits/qits-mirror-node-go:<tag>, not"
	for _, bad := range []string{
		"",
		registry + "/qits/qits-mirror-node",
		registry + "/qits/qits-mirror-node-go:",
		registry + "/qits/qits-mirror-node-gox:1",
		registry + "/qits/qits-mirror-node-go@sha256:abcd",
		registry + "/qits/qits-mirror-node-go:bad tag",
		registry + "/" + GoImageRepository + ":1",
		"docker.io/qits/qits-mirror-node-go:1",
		"qits/qits-mirror-node-go:1",
	} {
		if _, err := p.ParseImage(bad); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("ParseImage(%q) = %v, want %q", bad, err, want)
		}
	}
	// A mirror's image is no runner's.
	if _, err := pinsFor(t).ParseImage(registry + "/" + GoMirrorRepository + ":1"); err == nil {
		t.Error("a mirror image was taken for a runner")
	}
}

// The line of Dockerfile.pins names a mirror a release produces, the Java one or the Go one.
func TestTheMirrorLineNamesAMirror(t *testing.T) {
	if !slices.Contains(mirrorRepositories, config.PinnedMirrorNodeImage) {
		t.Fatalf("Dockerfile.pins names %q, want one of %v", config.PinnedMirrorNodeImage, mirrorRepositories)
	}
}

// What the readers of GET /system/api/pins refuse, and the whole answer with it, are no coordinates.
func TestCoordinatesRefuseWhatTheReadersOfThePinsRefuse(t *testing.T) {
	p := mirrorPinsFor(JavaMirrorRepository, "1", "registry.qits.example.org")
	if repo, tag, err := p.Coordinates("registry.qits.example.org/qits/qits-mirror-node-go:1"); err != nil || repo != GoMirrorRepository || tag != "1" {
		t.Fatalf("Coordinates = %q %q %v", repo, tag, err)
	}
	for _, bad := range []string{
		"registry.qits.example.org/ghcr.io/qits/mirror:1",
		"registry.qits.example.org/qits//mirror:1",
		"registry.qits.example.org/mirror:1",
		"registry.qits.example.org/qits/mirror:a b",
	} {
		if repo, tag, err := p.Coordinates(bad); err == nil {
			t.Errorf("Coordinates(%q) = %q %q", bad, repo, tag)
		}
	}
}
