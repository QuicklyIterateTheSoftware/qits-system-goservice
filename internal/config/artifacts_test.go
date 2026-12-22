package config

import "testing"

// qits-artifacts is reached at registry.qits.<domain>, as every other service reaches it; there is
// no artifacts.qits.<domain> host, so a default there refused every runner image pin (qits-4786).
func TestArtifactsURLDefaultsToTheRegistryHost(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.org")
	t.Setenv("QITS_ARTIFACTS_URL", "")
	if got, want := FromEnv().Targets.ArtifactsURL, "https://registry.qits.example.org/artifacts"; got != want {
		t.Errorf("default = %q, want %q", got, want)
	}
	t.Setenv("QITS_ARTIFACTS_URL", "http://dev-qits-artifacts:8080/artifacts")
	if got := FromEnv().Targets.ArtifactsURL; got != "http://dev-qits-artifacts:8080/artifacts" {
		t.Errorf("set = %q", got)
	}
}
