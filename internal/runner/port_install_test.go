package runner

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const portOnboardingToken = "qits_onb_t_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"

func portStatus(t *testing.T, err error) int {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a syserr", err)
	}
	return se.Status
}

func portConfig(domain, pin string) config.Config {
	cfg := config.Config{Domain: domain}
	cfg.Targets.RunnerPin = pin
	cfg.Targets.RunnerImage = GoImageRepository
	return cfg
}

func TestAddressesFromTheDomain(t *testing.T) {
	a := NewAddresses(portConfig(" example.org ", ""))
	for name, got := range map[string][2]string{
		"service":        {a.ServiceBase(), "https://system.qits.example.org"},
		"registry":       {a.RegistryHost(), "registry.qits.example.org"},
		"network-access": {a.NetworkAccessURL(), "https://network-access.qits.example.org/network-access"},
		"token":          {a.TokenURL(), "https://idp.qits.example.org/idp/token"},
		"artifacts":      {a.ArtifactsURL(), "https://artifacts.qits.example.org"},
		"onboarding":     {a.OnboardingPublicBase(), "https://public.qits.example.org/onboarding"},
		"domain":         {a.Domain(), "example.org"},
		"mirror":         {a.MirrorURL(), "https://registry.qits.example.org"},
		"go prefix":      {a.GoModulePrefix(), "qits.example.org"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
	want := map[string]string{
		"quay.io":                    "registry.qits.example.org/quay",
		"registry.access.redhat.com": "registry.qits.example.org/redhat",
		"docker.io":                  "registry.qits.example.org/hub",
	}
	if got := a.RegistryMirrors(); !reflect.DeepEqual(got, want) {
		t.Errorf("mirrors = %v", got)
	}
	if err := a.RequireConfigured(); err != nil {
		t.Errorf("RequireConfigured: %v", err)
	}
	// A configured runner registry wins over the domain's.
	cfg := portConfig("example.org", "")
	cfg.Targets.RunnerRegistry = "mirror.example.net:5000"
	if got := NewAddresses(cfg).MirrorHost(); got != "mirror.example.net:5000" {
		t.Errorf("configured registry = %q", got)
	}
}

func TestAddressesWithoutADomain(t *testing.T) {
	cfg := config.Config{IdpURL: "http://qits-idp:8080/idp/"}
	a := NewAddresses(cfg)
	if got := a.TokenURL(); got != "http://qits-idp:8080/idp/token" {
		t.Errorf("token = %q", got)
	}
	if a.MirrorURL() != "" || a.GoModulePrefix() != "" || len(a.RegistryMirrors()) != 0 || a.NetworkAccessURL() != "" || a.ServiceBase() != "" {
		t.Errorf("domainless addresses = %+v", a)
	}
	if err := a.RequireConfigured(); portStatus(t, err) != http.StatusServiceUnavailable {
		t.Errorf("RequireConfigured = %v", err)
	}
}

func TestPinsImage(t *testing.T) {
	cfg := config.Config{}
	if got := NewPins(cfg).Image(); got != "" {
		t.Errorf("unpinned image = %q", got)
	}
	cfg.Targets.RunnerPin = " 2026.1 "
	cfg.Targets.RunnerImage = "/qits/runner"
	p := NewPins(cfg)
	if p.Version() != "2026.1" || p.Image() != "qits/runner:2026.1" {
		t.Errorf("registryless image = %q %q", p.Version(), p.Image())
	}
	cfg.Targets.RunnerRegistry = "registry.example.org/"
	if got := NewPins(cfg).Image(); got != "registry.example.org/qits/runner:2026.1" {
		t.Errorf("image = %q", got)
	}
}

func TestScriptRendersThePinnedImageAndEveryPlaceholder(t *testing.T) {
	out := renderScript(t)
	for _, want := range []string{
		"registry.example.org/qits/qits-system-runner-go:1.2.3",
		"https://network-access.qits.example.org/network-access",
		"QITS_SYSTEM_RUNNER_DOCKER_TIMEOUT QITS_SYSTEM_RUNNER_PULL_TIMEOUT",
		"-v /sys/fs/cgroup:/qits/host-cgroup:ro",
		"/var/lib/qits-system-runner",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script lacks %q", want)
		}
	}
}

func TestScriptRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  func() config.Config
		want string
	}{
		{"no pin", func() config.Config { return portConfig("example.org", "") }, "No qits-system-runner version is pinned"},
		{"bad registry", func() config.Config {
			c := portConfig("example.org", "1.2.3")
			c.Targets.RunnerRegistry = "reg/with/path"
			return c
		}, "registry host 'reg/with/path'"},
		{"bad version", func() config.Config { return portConfig("example.org", "1.2.3;rm") }, "runner version '1.2.3;rm'"},
		{"bad network-access url", func() config.Config {
			c := portConfig("under_score.org", "1.2.3")
			c.Targets.RunnerRegistry = "registry.example.org"
			return c
		}, "network-access URL"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewInstallScript(NewAddresses(c.cfg()), NewPins(c.cfg())).Script()
			if err == nil || !strings.Contains(err.Error(), c.want) || portStatus(t, err) != http.StatusServiceUnavailable {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// A template that lost a placeholder, or carries one nothing fills, never renders.
func TestScriptRefusesADriftedTemplate(t *testing.T) {
	orig := installScriptTemplate
	t.Cleanup(func() { installScriptTemplate = orig })
	s := NewInstallScript(NewAddresses(portConfig("example.org", "1.2.3")), NewPins(portConfig("example.org", "1.2.3")))

	installScriptTemplate = strings.ReplaceAll(orig, "{{KVM}}", "")
	if _, err := s.Script(); err == nil || !strings.Contains(err.Error(), "has no {{KVM}}") {
		t.Fatalf("missing marker err = %v", err)
	}
	installScriptTemplate = orig + "\n{{UNKNOWN}}\n"
	if _, err := s.Script(); err == nil || !strings.Contains(err.Error(), "placeholder nothing fills") {
		t.Fatalf("unfilled marker err = %v", err)
	}
}

func TestRequireRenderable(t *testing.T) {
	if err := NewInstallScript(NewAddresses(config.Config{}), NewPins(config.Config{})).RequireRenderable(); err == nil {
		t.Fatal("a domainless script is renderable")
	}
	cfg := portConfig("example.org", "1.2.3")
	cfg.Targets.OnboardingPublicBase = "ftp://public.example.org"
	if err := NewInstallScript(NewAddresses(cfg), NewPins(cfg)).RequireRenderable(); err == nil || !strings.Contains(err.Error(), "onboarding base") {
		t.Fatalf("bad onboarding base err = %v", err)
	}
	unpinned := portConfig("example.org", "")
	if err := NewInstallScript(NewAddresses(unpinned), NewPins(unpinned)).RequireRenderable(); err == nil {
		t.Fatal("an unpinned script is renderable")
	}
	ok := portConfig("example.org", "1.2.3")
	if err := NewInstallScript(NewAddresses(ok), NewPins(ok)).RequireRenderable(); err != nil {
		t.Fatalf("RequireRenderable: %v", err)
	}
}

func TestLineRefusals(t *testing.T) {
	good := portConfig("example.org", "1.2.3")
	badPublic := portConfig("example.org", "1.2.3")
	badPublic.Targets.OnboardingPublicBase = "https://public.example.org/on boarding"
	for _, c := range []struct {
		name               string
		cfg                config.Config
		target, reg, onb   string
		wantStatus         int
		wantMessageContain string
	}{
		{"no service base", config.Config{}, "t1", "tok", portOnboardingToken, http.StatusServiceUnavailable, "service base"},
		{"bad onboarding base", badPublic, "t1", "tok", portOnboardingToken, http.StatusServiceUnavailable, "onboarding base"},
		{"empty registration token", good, "t1", "", portOnboardingToken, http.StatusBadGateway, "registration token"},
		{"quoting registration token", good, "t1", "tok'; rm -rf /", portOnboardingToken, http.StatusBadGateway, "registration token"},
		{"long registration token", good, "t1", strings.Repeat("a", 1025), portOnboardingToken, http.StatusBadGateway, "registration token"},
		{"bad onboarding token", good, "t1", "tok", "qits_onb_t_short", http.StatusServiceUnavailable, "onboarding"},
		{"bad target id", good, "-t1", "tok", portOnboardingToken, http.StatusBadRequest, "runner's id"},
		{"quoting target id", good, "t1'", "tok", portOnboardingToken, http.StatusBadRequest, "runner's id"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewInstallScript(NewAddresses(c.cfg), NewPins(c.cfg)).Line(c.target, c.reg, c.onb, "", 1)
			if err == nil || portStatus(t, err) != c.wantStatus || !strings.Contains(err.Error(), c.wantMessageContain) {
				t.Fatalf("err = %v, want %d %q", err, c.wantStatus, c.wantMessageContain)
			}
		})
	}
}

func TestLineRaisesSlotsToOne(t *testing.T) {
	cfg := portConfig("example.org", "1.2.3")
	got, err := NewInstallScript(NewAddresses(cfg), NewPins(cfg)).Line("t1", "tok", portOnboardingToken, "", 0)
	if err != nil {
		t.Fatalf("Line: %v", err)
	}
	if !strings.HasSuffix(got, " QITS_SYSTEM_RUNNER_SLOTS='1' sh") {
		t.Fatalf("line = %s", got)
	}
}

func TestLoginCommand(t *testing.T) {
	for _, c := range []struct{ volume, image, harness, want string }{
		{"vol", "img", "claude", "docker run --rm -it -v vol:/home/developer/.claude img claude"},
		{"vol", "img", "", "docker run --rm -it -v vol:/home/developer/.claude img claude"},
		{"vol", "img", " KIMI ", "docker run --rm -it -v vol:/home/developer/.claude -v vol-kimi:/home/developer/.kimi img kimi login"},
		{"vol", "img", " AGY ", "docker run --rm -it --user 1000 --entrypoint agy -v vol:/claude-home -e HOME=/claude-home -e AGY_CLI_DISABLE_AUTO_UPDATE=true img --no-server --output-format text -p 'Reply with OK'"},
		{" ", "img", "claude", "docker run --rm -it -v qits-system-runner-credentials:/home/developer/.claude img claude"},
	} {
		if got := LoginCommand(c.volume, c.image, c.harness); got != c.want {
			t.Errorf("LoginCommand(%q,%q,%q) = %s", c.volume, c.image, c.harness, got)
		}
	}
}
