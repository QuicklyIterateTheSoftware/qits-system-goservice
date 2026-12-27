package runner

import (
	"crypto/ed25519"
	"time"

	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"qits.wohlben.eu/qits-integrations-golib/downloadkey"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

func renderScript(t *testing.T) string {
	t.Helper()
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	cfg.Targets.RunnerRegistry = "registry.example.org"
	cfg.Targets.RunnerImage = GoImageRepository
	out, err := NewInstallScript(NewAddresses(cfg), NewPins(cfg)).Script()
	if err != nil {
		t.Fatalf("Script: %v", err)
	}
	return out
}

func TestScriptCarriesKvmBlockRightAfterKernelLogBlock(t *testing.T) {
	out := renderScript(t)
	if strings.Contains(out, "{{") {
		t.Fatalf("unfilled placeholder in script")
	}
	if !strings.Contains(out, kernelLogBlock+kvmBlock+"    -e \"") {
		t.Fatalf("kvm block does not follow the kernel-log block directly")
	}
	if strings.Count(out, "/dev/kvm") != 3 {
		t.Fatalf("expected /dev/kvm exactly in the comment, test and device flag, got %d", strings.Count(out, "/dev/kvm"))
	}
}

func TestKvmBlockIsTheJavaConstantByteForByte(t *testing.T) {
	// InstallScript.KVM_BLOCK in qits-runner-javalib, with RunnerIdentity.KVM/KVM_DEVICE = /dev/kvm.
	java := "\n" +
		"  # This kind hands /dev/kvm on to its leases, where the node has one: docker run --device\n" +
		"  # fails outright on a host without it, and a runner start must not.\n" +
		"  if [ -c /dev/kvm ]; then\n" +
		"    set -- \"$@\" --device /dev/kvm\n" +
		"  fi\n" +
		"  set -- \"$@\" \\\n"
	if kvmBlock != java {
		t.Fatalf("kvmBlock drifted from the Java KVM_BLOCK:\n%q\n%q", kvmBlock, java)
	}
}

// qits-4232: the install line needs no tunnel. It pipes qits-onboarding's public one-line script
// into a root shell with the onboarding token first and the runner's four values unchanged after
// it; onboarding's script reads them from that environment and hands them to install.sh.
func TestLineGoesThroughOnboarding(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	onb := "qits_onb_t_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	got, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", onb, "", 3)
	if err != nil {
		t.Fatalf("Line: %v", err)
	}
	want := "curl -fsSL https://public.qits.example.org/onboarding | sudo env" +
		" QITS_ONBOARDING_TOKEN='qits_onb_t_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8'" +
		" QITS_SYSTEM_RUNNER_URL='https://system.qits.example.org'" +
		" QITS_SYSTEM_RUNNER_ID='00000000-0000-4000-8000-000000000001'" +
		" QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='qits_tok_reg-1'" +
		" QITS_SYSTEM_RUNNER_SLOTS='3' sh"
	if got != want {
		t.Fatalf("line:\n got %s\nwant %s", got, want)
	}
}

func TestLineTakesTheOnboardingPublicBaseFromConfig(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.OnboardingPublicBase = "https://public.example.net/onboarding/"
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	got, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1",
		"qits_onb_t_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "", 1)
	if err != nil {
		t.Fatalf("Line: %v", err)
	}
	if !strings.HasPrefix(got, "curl -fsSL https://public.example.net/onboarding | sudo env ") {
		t.Fatalf("line does not pipe the configured base: %s", got)
	}
}

func TestLineRefusesAnOnboardingTokenItCannotCarry(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	for _, tok := range []string{"", "qits_onb_d_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "qits_onb_t_x'; rm -rf /", "qits_onb_t_short"} {
		if _, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", tok, "", 1); err == nil {
			t.Errorf("Line carried the onboarding token %q", tok)
		}
	}
}

// qits-4232: a node that joined through the onboarding line runs qits-node-tunnel already, so
// join_network returns before it downloads or joins anything.
func TestScriptSkipsTheJoinWhenTheNodeTunnelIsActive(t *testing.T) {
	out := renderScript(t)
	start := strings.Index(out, "join_network() {")
	if start < 0 {
		t.Fatal("no join_network in the script")
	}
	body := out[start:]
	guard := "  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet qits-node-tunnel; then\n    return 0\n  fi\n"
	if !strings.HasPrefix(body, "join_network() {\n"+guard) {
		t.Fatalf("join_network does not open with the active-tunnel guard:\n%s", body[:min(len(body), 400)])
	}
	if strings.Contains(out, "reaches the platform publicly") {
		t.Fatal("the stale comment is still in the script")
	}
}

// The guard above, run: with qits-node-tunnel active join_network downloads nothing; with it
// inactive (and not root, as this test runs) it goes on to the join's own checks.
func TestJoinNetworkReturnsAtOnceWhenTheNodeTunnelIsActive(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	out := renderScript(t)
	funcs := strings.TrimSuffix(strings.TrimRight(out, "\n"), "main \"$@\"")
	for _, tc := range []struct {
		active   string
		wantCurl bool
		wantWarn bool
	}{{"0", false, false}, {"3", false, true}} {
		dir := t.TempDir()
		stub := func(name, body string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		stub("systemctl", `echo "systemctl $*" >> "`+dir+`/calls"; exit `+tc.active)
		stub("curl", `echo "curl $*" >> "`+dir+`/calls"; exit 1`)
		stub("id", `echo 1000`)
		script := filepath.Join(dir, "install.sh")
		if err := os.WriteFile(script, []byte(funcs+"\njoin_network\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", script)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		combined, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("active=%s: join_network failed: %v\n%s", tc.active, err, combined)
		}
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if !strings.Contains(string(calls), "systemctl is-active --quiet qits-node-tunnel") {
			t.Errorf("active=%s: join_network did not ask systemd about qits-node-tunnel: %s", tc.active, calls)
		}
		if got := strings.Contains(string(calls), "curl "); got != tc.wantCurl {
			t.Errorf("active=%s: curl called = %v, want %v: %s", tc.active, got, tc.wantCurl, calls)
		}
		if got := strings.Contains(string(combined), "warning: not root"); got != tc.wantWarn {
			t.Errorf("active=%s: warned about root = %v, want %v: %s", tc.active, got, tc.wantWarn, combined)
		}
	}
}

// qits-5197: a token that carries a download key sends it in the Qits-Key header of the curl, the
// public entry asking for it on every request; nothing else about the line changes. A token whose
// key is not well-formed, or that holds anything a shell would read, is refused.
func TestLineSendsTheDownloadKeyOfTheToken(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	seed := make([]byte, ed25519.SeedSize)
	var id [16]byte
	for i := range seed {
		seed[i] = byte(i)
	}
	for i := range id {
		id[i] = byte(0x10 + i)
	}
	key := downloadkey.Issue(ed25519.NewKeyFromSeed(seed), id, time.Unix(4102444800, 0))
	secret := "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	got, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", "qits_onb_t_"+key+"~"+secret, "", 1)
	if err != nil {
		t.Fatalf("Line: %v", err)
	}
	want := "curl -fsSL -H 'Qits-Key: " + key + "' https://public.qits.example.org/onboarding | sudo env" +
		" QITS_ONBOARDING_TOKEN='qits_onb_t_" + key + "~" + secret + "'" +
		" QITS_SYSTEM_RUNNER_URL='https://system.qits.example.org'" +
		" QITS_SYSTEM_RUNNER_ID='00000000-0000-4000-8000-000000000001'" +
		" QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='qits_tok_reg-1'" +
		" QITS_SYSTEM_RUNNER_SLOTS='1' sh"
	if got != want {
		t.Fatalf("line:\n got %s\nwant %s", got, want)
	}
	dot := strings.Replace(key, ".", "x", 1) // same length, not a key
	for _, tok := range []string{
		"qits_onb_t_" + dot + "~" + secret,
		"qits_onb_t_" + key[:134] + "'~" + secret,
		"qits_onb_t_" + key + "~" + secret + "x",
		"qits_onb_t_" + key + secret,
	} {
		if _, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", tok, "", 1); err == nil {
			t.Errorf("Line carried the onboarding token %q", tok)
		}
	}
}

func TestLineTakesTheOnboardingBaseFromTheTokensPageURL(t *testing.T) {
	const tok = "qits_onb_t_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	const def = "https://public.qits.example.org/onboarding"
	const tail = "/?k=qk1.a.b.c#t=" + tok
	for _, c := range []struct {
		name, override, pageURL, want string
		warns                         bool
	}{
		{name: "old host", pageURL: def + tail, want: def},
		{name: "old shape token", pageURL: def + "/#t=" + tok, want: def},
		{name: "new host with port", pageURL: "https://qits.public.example.org:8443/onboarding" + tail, want: "https://qits.public.example.org:8443/onboarding"},
		{name: "new host without port", pageURL: "https://qits.public.example.org/onboarding" + tail, want: "https://qits.public.example.org/onboarding"},
		{name: "foreign host", pageURL: "https://qits.public.example.net/onboarding" + tail, want: def, warns: true},
		{name: "host under a foreign one", pageURL: "https://qits.public.example.org.evil.test/onboarding" + tail, want: def, warns: true},
		{name: "userinfo", pageURL: "https://qits.public.example.org@evil.test/onboarding" + tail, want: def, warns: true},
		{name: "not https", pageURL: "http://qits.public.example.org/onboarding" + tail, want: def, warns: true},
		{name: "shell in the path", pageURL: "https://qits.public.example.org/onboarding;reboot" + tail, want: def, warns: true},
		{name: "space", pageURL: "https://qits.public.example.org/on boarding" + tail, want: def, warns: true},
		{name: "bad port", pageURL: "https://qits.public.example.org:x/onboarding" + tail, want: def, warns: true},
		{name: "not a URL", pageURL: "#t=" + tok, want: def, warns: true},
		{name: "missing", want: def, warns: true},
		{name: "override", override: "https://public.example.net/onboarding", pageURL: "https://qits.public.example.org/onboarding" + tail, want: "https://public.example.net/onboarding"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			cfg := config.Config{Domain: "example.org"}
			cfg.Targets.OnboardingPublicBase = c.override
			got, err := NewInstallScript(NewAddresses(cfg), NewPins(cfg)).Line(
				"00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", tok, c.pageURL, 1)
			if err != nil {
				t.Fatalf("Line: %v", err)
			}
			if !strings.HasPrefix(got, "curl -fsSL "+c.want+" | sudo env ") {
				t.Errorf("line does not pipe %s: %s", c.want, got)
			}
			if warned := logged.Len() > 0; warned != c.warns {
				t.Errorf("warned = %v: %s", warned, logged.String())
			}
			if strings.Contains(logged.String(), tok) {
				t.Errorf("the log holds the token: %s", logged.String())
			}
		})
	}
}
