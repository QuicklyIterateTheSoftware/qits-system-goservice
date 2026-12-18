package config

import "testing"

// The pins are whatever Dockerfile.pins holds: qits-maintenance bumps that file, so no test
// names a version of it (qits-3983).
func TestPinsComeFromDockerfilePins(t *testing.T) {
	for name, got := range map[string]string{
		"SYSTEM_RUNNER": PinnedSystemRunnerVersion,
		"MIRROR_NODE":   PinnedMirrorNodeImageVersion,
	} {
		want, err := parsePin(dockerfilePins, name)
		if err != nil {
			t.Fatalf("Dockerfile.pins: %v", err)
		}
		if got == "" || got != want {
			t.Errorf("pin %s = %q, want %q from Dockerfile.pins", name, got, want)
		}
	}
}

func TestParsePinTakesTheTag(t *testing.T) {
	text := "# pins\nARG OTHER=registry.qits.${QITS_DOMAIN}/qits/other:1\n" +
		"ARG SYSTEM_RUNNER=registry.qits.${QITS_DOMAIN}/qits/qits-system-runner:2000.101.1\n"
	got, err := parsePin(text, "SYSTEM_RUNNER")
	if err != nil || got != "2000.101.1" {
		t.Errorf("parsePin = %q, %v; want 2000.101.1", got, err)
	}
}

func TestParsePinRejectsMissing(t *testing.T) {
	if _, err := parsePin("# nothing here\n", "SYSTEM_RUNNER"); err == nil {
		t.Error("expected error for missing ARG")
	}
	if _, err := parsePin("ARG SYSTEM_RUNNER=host/img:\n", "SYSTEM_RUNNER"); err == nil {
		t.Error("expected error for empty tag")
	}
}
