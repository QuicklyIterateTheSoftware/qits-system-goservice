package runner_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
)

// TestNodeMirrorBases pins the three bases the ack hands the node mirror
// (qits-4052). The mirror adds /events/…, /projects/api/… itself and reads git
// under /git, so the service's own /events and /projects paths must not reach it.
func TestNodeMirrorBases(t *testing.T) {
	cfg := config.Config{
		Domain:    "example.org",
		EventsURL: "https://events.qits.example.org/events",
		Targets:   config.TargetsConfig{ProjectsURL: "https://projects.qits.example.org/projects"},
	}
	a := runner.NewAddresses(cfg)
	for name, got := range map[string][2]string{
		"githost":  {a.GithostURL(), "https://githost.qits.example.org/git"},
		"events":   {a.EventsURL(), "https://events.qits.example.org"},
		"projects": {a.ProjectsURL(), "https://projects.qits.example.org"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s base = %q, want %q", name, got[0], got[1])
		}
	}
}

// TestNodeMirrorBasesWithoutDomain strips the service path from the configured URLs.
func TestNodeMirrorBasesWithoutDomain(t *testing.T) {
	cfg := config.Config{
		EventsURL: "http://qits-events:8080/events/",
		Targets:   config.TargetsConfig{ProjectsURL: "http://qits-projects:8080/projects"},
	}
	a := runner.NewAddresses(cfg)
	if got := a.EventsURL(); got != "http://qits-events:8080" {
		t.Errorf("events base = %q", got)
	}
	if got := a.ProjectsURL(); got != "http://qits-projects:8080" {
		t.Errorf("projects base = %q", got)
	}
}
