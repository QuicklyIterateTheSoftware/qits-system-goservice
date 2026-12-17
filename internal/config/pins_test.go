package config

import "testing"

func TestPinsParsedFromDockerfilePins(t *testing.T) {
	if PinnedSystemRunnerVersion != "2026.1217.110530" {
		t.Errorf("runner pin = %q", PinnedSystemRunnerVersion)
	}
	if PinnedMirrorNodeImageVersion != "2026.1217.93235" {
		t.Errorf("mirror pin = %q", PinnedMirrorNodeImageVersion)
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
