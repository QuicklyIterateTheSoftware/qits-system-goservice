package config

import "testing"

func TestWorkspacesURL(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.org")
	t.Setenv("QITS_WORKSPACES_URL", "")
	if got, want := FromEnv().Targets.WorkspacesURL, "https://workspaces.qits.example.org/workspaces"; got != want {
		t.Errorf("default = %q, want %q", got, want)
	}
	t.Setenv("QITS_WORKSPACES_URL", "http://workspaces.test/workspaces")
	if got := FromEnv().Targets.WorkspacesURL; got != "http://workspaces.test/workspaces" {
		t.Errorf("set = %q", got)
	}
}
