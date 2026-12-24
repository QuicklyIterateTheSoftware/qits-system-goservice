package config

import "testing"

// The pins are whatever Dockerfile.pins holds: qits-maintenance bumps that file, so no test
// names a version of it (qits-3983).
func TestPinsComeFromDockerfilePins(t *testing.T) {
	for name, got := range map[string]string{
		"SYSTEM_RUNNER": PinnedSystemRunnerImage + ":" + PinnedSystemRunnerVersion,
		"MIRROR_NODE":   PinnedMirrorNodeImage + ":" + PinnedMirrorNodeImageVersion,
	} {
		image, tag, err := parsePin(dockerfilePins, name)
		if err != nil {
			t.Fatalf("Dockerfile.pins: %v", err)
		}
		if want := image + ":" + tag; got != want {
			t.Errorf("pin %s = %q, want %q from Dockerfile.pins", name, got, want)
		}
	}
}

// The line decides the image and its version together (qits-4816). Which image is a runner is
// runner.Pins.Validate's to say, not the parser's: the Go runner's alone (qits-4294).
func TestParsePinTakesTheImageAndTheTag(t *testing.T) {
	for _, want := range []string{"qits/qits-system-runner-go", "qits/other"} {
		text := "# pins\nARG OTHER=registry.qits.${QITS_DOMAIN}/qits/other:1\n" +
			"ARG SYSTEM_RUNNER=registry.qits.${QITS_DOMAIN}/" + want + ":2000.101.1\n"
		image, tag, err := parsePin(text, "SYSTEM_RUNNER")
		if err != nil || image != want || tag != "2000.101.1" {
			t.Errorf("parsePin = %q, %q, %v; want %s, 2000.101.1", image, tag, err, want)
		}
	}
}

// Without an override the default runner is the pinned line's image at its version; each variable
// overrides its own half.
func TestTheRunnerPinComesFromTheLine(t *testing.T) {
	wantImage, wantVersion, err := parsePin(dockerfilePins, "SYSTEM_RUNNER")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_IMAGE", "")
	t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_PIN", "")
	if got := FromEnv().Targets; got.RunnerImage != wantImage || got.RunnerPin != wantVersion {
		t.Errorf("runner = %q %q, want %q %q", got.RunnerImage, got.RunnerPin, wantImage, wantVersion)
	}
	t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_PIN", "1.2.3")
	if got := FromEnv().Targets; got.RunnerImage != wantImage || got.RunnerPin != "1.2.3" {
		t.Errorf("runner with a version = %q %q", got.RunnerImage, got.RunnerPin)
	}
	t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_IMAGE", "qits/other-runner")
	if got := FromEnv().Targets; got.RunnerImage != "qits/other-runner" || got.RunnerPin != "1.2.3" {
		t.Errorf("runner with both = %q %q", got.RunnerImage, got.RunnerPin)
	}
}

// The node mirror's likewise (qits-5049): the line gives its name too, and each variable overrides
// its own half as before.
func TestTheMirrorPinComesFromTheLine(t *testing.T) {
	wantImage, wantVersion, err := parsePin(dockerfilePins, "MIRROR_NODE")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ envImage, envVersion, image, version string }{
		{"", "", wantImage, wantVersion},
		{"", "1.2.3", wantImage, "1.2.3"},
		{"qits/other-mirror", "", "qits/other-mirror", wantVersion},
		{"qits/other-mirror", "1.2.3", "qits/other-mirror", "1.2.3"},
	} {
		t.Setenv("QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE", c.envImage)
		t.Setenv("QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE_VERSION", c.envVersion)
		if got := FromEnv().Targets; got.MirrorNodeImage != c.image || got.MirrorNodeImageVersion != c.version {
			t.Errorf("%+v: mirror = %q %q", c, got.MirrorNodeImage, got.MirrorNodeImageVersion)
		}
	}
}

func TestParsePinRejectsMissing(t *testing.T) {
	if _, _, err := parsePin("# nothing here\n", "SYSTEM_RUNNER"); err == nil {
		t.Error("expected error for missing ARG")
	}
	if _, _, err := parsePin("ARG SYSTEM_RUNNER=host/img:\n", "SYSTEM_RUNNER"); err == nil {
		t.Error("expected error for empty tag")
	}
}
