package runner

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

// The per-target runner pin (qits-4294).

func pinsFor(t *testing.T) *Pins {
	t.Helper()
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "2026.1222.33227"
	cfg.Targets.RunnerRegistry = "registry.qits.example.org"
	cfg.Targets.RunnerImage = "qits/qits-system-runner"
	return NewPins(cfg)
}

func TestPinForATargetWithoutItsOwnImageIsTheServicePin(t *testing.T) {
	p := pinsFor(t)
	blank := "  "
	for _, override := range []*string{nil, &blank} {
		got := p.ForTarget(override)
		want := Pin{Version: "2026.1222.33227", Image: "registry.qits.example.org/qits/qits-system-runner:2026.1222.33227", Source: PinSourceService}
		if got != want {
			t.Errorf("ForTarget(%v) = %+v, want %+v", override, got, want)
		}
	}
}

func TestPinForATargetWithItsOwnImageIsThatImage(t *testing.T) {
	p := pinsFor(t)
	own := "registry.qits.example.org/qits/qits-system-runner:2026.1223.1"
	got := p.ForTarget(&own)
	want := Pin{Version: "2026.1223.1", Image: own, Source: PinSourceTarget}
	if got != want {
		t.Fatalf("ForTarget = %+v, want %+v", got, want)
	}
}

func TestPinOfAnImageThatNoLongerParsesFallsBackToTheServicePin(t *testing.T) {
	p := pinsFor(t)
	stale := "registry.other.org/qits/qits-system-runner:2026.1223.1"
	if got := p.ForTarget(&stale); got.Source != PinSourceService || got.Version != "2026.1222.33227" {
		t.Fatalf("ForTarget = %+v, want the service pin", got)
	}
}

func TestPinUpgradeFrom(t *testing.T) {
	pin := Pin{Version: "2026.2", Image: "r/qits/qits-system-runner:2026.2"}
	for runnerVersion, want := range map[string]string{"2026.1": "2026.2", "2026.2": "", "": ""} {
		if got := pin.UpgradeFrom(runnerVersion); got != want {
			t.Errorf("UpgradeFrom(%q) = %q, want %q", runnerVersion, got, want)
		}
	}
	if got := (Pin{}).UpgradeFrom("2026.1"); got != "" {
		t.Errorf("nothing pinned upgrades to %q", got)
	}
}

func TestParseImageTakesOnlyATagOfTheServicePinsRepository(t *testing.T) {
	p := pinsFor(t)
	if tag, err := p.ParseImage(" registry.qits.example.org/qits/qits-system-runner:2026.1223.1 "); err != nil || tag != "2026.1223.1" {
		t.Fatalf("ParseImage = %q, %v", tag, err)
	}
	goRef := "registry.qits.example.org/qits/qits-system-runner-go:2026.1224.1"
	if tag, err := p.ParseImage(goRef); err != nil || tag != "2026.1224.1" {
		t.Fatalf("ParseImage(go) = %q, %v", tag, err)
	}
	if got := p.ForTarget(&goRef); got != (Pin{Version: "2026.1224.1", Image: goRef, Source: PinSourceTarget}) {
		t.Fatalf("ForTarget(go) = %+v", got)
	}
	for _, bad := range []string{
		"",
		"registry.qits.example.org/qits/qits-system-runner-gox:2026.1",
		"registry.qits.example.org/qits/other:2026.1",
		"registry.qits.example.org/qits/qits-system-runner-go",
		"registry.qits.example.org/qits/qits-system-runner-go@sha256:abcd",
		"docker.io/qits/qits-system-runner-go:2026.1",
		"registry.qits.example.org/qits/qits-system-runner",
		"registry.qits.example.org/qits/qits-system-runner:",
		"registry.qits.example.org/qits/qits-system-runner@sha256:abcd",
		"registry.qits.example.org/qits/qits-system-runner:1.0@sha256:abcd",
		"registry.qits.example.org/qits/workspace:2026.1",
		"docker.io/qits/qits-system-runner:2026.1",
		"qits/qits-system-runner:2026.1",
		"registry.qits.example.org:5000/qits/qits-system-runner",
		"registry.qits.example.org/qits/qits-system-runner:bad tag",
		"registry.qits.example.org/qits/qits-system-runner:2026.1;rm -rf /",
	} {
		if _, err := p.ParseImage(bad); err == nil || !strings.Contains(err.Error(), "registry.qits.example.org/qits/qits-system-runner:<tag> or registry.qits.example.org/qits/qits-system-runner-go:<tag>") {
			t.Errorf("ParseImage(%q) = %v, want a 400 naming the repository", bad, err)
		}
	}
}

func TestScriptForInstallsTheGivenVersion(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	cfg.Targets.RunnerRegistry = "registry.example.org"
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	out, err := s.ScriptFor("2.0.0")
	if err != nil {
		t.Fatalf("ScriptFor: %v", err)
	}
	if !strings.Contains(out, "registry.example.org/qits/qits-system-runner:2.0.0") || strings.Contains(out, ":1.2.3") {
		t.Fatalf("ScriptFor rendered another image")
	}
	if def, _ := s.Script(); !strings.Contains(def, "registry.example.org/qits/qits-system-runner:1.2.3") {
		t.Fatalf("Script does not render the service pin")
	}
	if _, err := s.ScriptFor(""); err == nil {
		t.Fatalf("ScriptFor(\"\") rendered a script")
	}
}

func TestRegistryMarkServingTakesADrainingSessionBack(t *testing.T) {
	r := NewRegistry(0, 0, 0, nil, nil)
	r.Register("t1", "c", newPortSender("c1"))
	r.MarkGreeted(t.Context(), "c1", "2026.1", nil, "2026.2")
	if r.Connected("t1") {
		t.Fatal("a draining session serves")
	}
	if !r.MarkServing("c1") || !r.Connected("t1") {
		t.Fatal("MarkServing did not take the session back")
	}
	if st, up, _ := r.ConnectionStateOf("t1"); st != ConnConnected || up != nil {
		t.Fatalf("state = %s %v", st, up)
	}
	if r.MarkServing("c1") || r.MarkServing("no-such") {
		t.Fatal("MarkServing of a serving or unknown session answers true")
	}
}

func TestScriptForImageRendersTheGivenImage(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	cfg.Targets.RunnerRegistry = "registry.example.org"
	cfg.Targets.RunnerImage = "qits/qits-system-runner"
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	img := "registry.example.org/qits/qits-system-runner-go:2026.1224.1"
	out, err := s.ScriptForImage(img)
	if err != nil {
		t.Fatalf("ScriptForImage: %v", err)
	}
	if !strings.Contains(out, "image='"+img+"'") {
		t.Fatalf("ScriptForImage rendered another image")
	}
	for _, bad := range []string{
		"", "registry.example.org/qits/qits-system-runner-gox:1", "registry.example.org/qits/other:1",
		"other.example.org/qits/qits-system-runner-go:1", "registry.example.org/qits/qits-system-runner-go:1'; rm -rf /",
	} {
		if _, err := s.ScriptForImage(bad); err == nil {
			t.Errorf("ScriptForImage(%q) rendered a script", bad)
		}
	}
}
