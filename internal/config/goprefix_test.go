package config

import (
	"os"
	"strings"
	"testing"
)

// The Go module prefix is the domain's unless it is set (qits-4823), and a value that could make
// foreign modules the platform's own is refused.
func TestGoModulePrefix(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	t.Setenv("QITS_GO_MODULE_PREFIX", "") // restores the caller's value after the test
	os.Unsetenv("QITS_GO_MODULE_PREFIX")
	if c := FromEnv(); c.GoModulePrefix() != "qits.example.test" || c.ValidateGoModulePrefix() != nil {
		t.Fatalf("unset: %q, %v", c.GoModulePrefix(), c.ValidateGoModulePrefix())
	}
	if got := (Config{}).GoModulePrefix(); got != "" {
		t.Errorf("without a domain = %q", got)
	}
	for _, v := range []string{"qits.example.org", " qits.a-b.example.org "} {
		t.Setenv("QITS_GO_MODULE_PREFIX", v)
		c := FromEnv()
		if err := c.ValidateGoModulePrefix(); err != nil || c.GoModulePrefix() != strings.TrimSpace(v) {
			t.Errorf("%q: %q, %v", v, c.GoModulePrefix(), err)
		}
		// Hosts stay the domain's.
		if c.Targets.RunnerRegistry != "registry.qits.example.test" || c.TerminalOriginDomain != "qits.example.test" {
			t.Errorf("%q moved a host: %q, %q", v, c.Targets.RunnerRegistry, c.TerminalOriginDomain)
		}
	}
	for _, bad := range []string{"", " ", "github.com", "golang.org", "example.org", "https://qits.example.org", "qits.example.org/", "qits.example.org/x",
		"qits", "qits.", "qits.org", "qits..org", "qits.example.org.", "qits.Example.org", "qits.example.org:443", "qits.example.org,github.com", "qits.*.org"} {
		t.Setenv("QITS_GO_MODULE_PREFIX", bad)
		if err := FromEnv().ValidateGoModulePrefix(); err == nil || !strings.Contains(err.Error(), "QITS_GO_MODULE_PREFIX") {
			t.Errorf("%q: %v, want an error that names the setting", bad, err)
		}
	}
}
