package config

import (
	"strings"
	"testing"
	"time"
)

func TestMustPinPanicsOnAMissingPin(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(r.(string), "NO_SUCH_PIN") {
			t.Fatalf("recover() = %v, want a panic naming NO_SUCH_PIN", r)
		}
	}()
	mustPin("NO_SUCH_PIN")
}

func TestEnvIntFallsBackOnEmptyAndGarbage(t *testing.T) {
	for _, c := range []struct {
		val  string
		want int
	}{
		{"", 7},
		{"  ", 7},
		{"42", 42},
		{" 13 ", 13},
		{"forty", 7},
	} {
		t.Setenv("QITS_PORT_TEST_INT", c.val)
		if got := envInt("QITS_PORT_TEST_INT", 7); got != c.want {
			t.Errorf("envInt(%q) = %d, want %d", c.val, got, c.want)
		}
	}
}

func TestEnvBoolAcceptsTheUsualSpellings(t *testing.T) {
	for _, c := range []struct {
		val      string
		fallback bool
		want     bool
	}{
		{"true", false, true},
		{"1", false, true},
		{"YES", false, true},
		{"false", true, false},
		{"0", true, false},
		{" No ", true, false},
		{"", true, true},
		{"maybe", false, false},
		{"maybe", true, true},
	} {
		t.Setenv("QITS_PORT_TEST_BOOL", c.val)
		if got := envBool("QITS_PORT_TEST_BOOL", c.fallback); got != c.want {
			t.Errorf("envBool(%q, %v) = %v, want %v", c.val, c.fallback, got, c.want)
		}
	}
}

func TestEnvDurationTakesGoAndISO8601(t *testing.T) {
	const fb = 9 * time.Second
	for _, c := range []struct {
		val  string
		want time.Duration
	}{
		{"", fb},
		{"90s", 90 * time.Second},
		{"PT30S", 30 * time.Second},
		{"PT5M", 5 * time.Minute},
		{"pt2h", 2 * time.Hour},
		{"P30D", 30 * 24 * time.Hour},
		{"P1DT2H3M4S", 24*time.Hour + 2*time.Hour + 3*time.Minute + 4*time.Second},
		{"PT", 0},
		{"P", 0},
		{"nonsense", fb},
	} {
		t.Setenv("QITS_PORT_TEST_DURATION", c.val)
		if got := envDuration("QITS_PORT_TEST_DURATION", fb); got != c.want {
			t.Errorf("envDuration(%q) = %v, want %v", c.val, got, c.want)
		}
	}
}

func TestParseISO8601DurationRejectsMalformed(t *testing.T) {
	for _, s := range []string{
		"30S",   // no leading P
		"PTS",   // unit without digits
		"PT5D",  // days in the time part
		"P5H",   // hours in the date part
		"P5M",   // months/minutes in the date part are refused
		"P5S",   // seconds in the date part
		"PT5X",  // unknown unit
		"PT5",   // trailing digits without unit
		"P1W",   // weeks are not supported
		"PT1H5", // trailing digits after a unit
	} {
		if d, ok := parseISO8601Duration(s); ok {
			t.Errorf("parseISO8601Duration(%q) = %v, true; want refused", s, d)
		}
	}
}

func TestSplitCSVDropsBlanks(t *testing.T) {
	got := splitCSV(" a, ,b ,,c")
	if strings.Join(got, "|") != "a|b|c" {
		t.Errorf("splitCSV = %q", got)
	}
	if got := splitCSV(""); len(got) != 0 {
		t.Errorf("splitCSV(\"\") = %q, want empty", got)
	}
}

func TestMirrorNodeImageRef(t *testing.T) {
	var c Config
	c.Targets.MirrorNodeImage = "/qits/mirror-node"
	c.Targets.MirrorNodeImageVersion = "1.2.3"
	if got := c.MirrorNodeImageRef(); got != "qits/mirror-node:1.2.3" {
		t.Errorf("without registry = %q", got)
	}
	c.Targets.RunnerRegistry = "registry.example.test/"
	if got := c.MirrorNodeImageRef(); got != "registry.example.test/qits/mirror-node:1.2.3" {
		t.Errorf("with registry = %q", got)
	}
}

func TestGlancesImage(t *testing.T) {
	c := Config{GlancesImageRepo: "registry.example.test/qits/glances", GlancesImageTag: "v4"}
	if got := c.GlancesImage(); got != "registry.example.test/qits/glances:v4" {
		t.Errorf("GlancesImage = %q", got)
	}
}

func TestAnEmptySlotImagePrefixIsRefused(t *testing.T) {
	if releasedSlotImagePrefix("") {
		t.Error("the empty prefix leads to a released image")
	}
	c := Config{}
	c.Targets.WorkspaceImage = "qits/workspace"
	c.Targets.SlotImages = []string{"registry.example.test/"}
	if err := c.ValidateSlotImages(); err == nil || !strings.Contains(err.Error(), `"registry.example.test/"`) {
		t.Errorf("a bare registry host as slot prefix: err = %v", err)
	}
}

func TestFromEnvReadsOverrides(t *testing.T) {
	t.Setenv("QITS_HTTP_PORT", "9191")
	t.Setenv("QITS_EVENTSTREAM_ENABLED", "false")
	t.Setenv("QITS_SHUTDOWN_DELAY", "PT3S")
	t.Setenv("QITS_SYSTEM_TERMINALS_MAX_SESSIONS", "9")
	cfg := FromEnv()
	if cfg.HTTPPort != 9191 || cfg.EventstreamEnabled || cfg.ShutdownDelay != 3*time.Second || cfg.TerminalMaxSessions != 9 {
		t.Errorf("FromEnv ignored overrides: port=%d es=%v delay=%v max=%d",
			cfg.HTTPPort, cfg.EventstreamEnabled, cfg.ShutdownDelay, cfg.TerminalMaxSessions)
	}
}

// The runners end a sign-in as EXPIRED 10 minutes after its start (Java: SignIns.DEADLINE, Go:
// signin.Timing.SignInDeadline). The service holds it a little longer, so that report comes first.
func TestSignInTimeoutOutlastsTheRunners(t *testing.T) {
	const runnerDeadline = 10 * time.Minute
	t.Setenv("QITS_SYSTEM_TARGETS_SIGN_IN_TIMEOUT", "")
	if got := FromEnv().Targets.SignInTimeout; got <= runnerDeadline || got > runnerDeadline+time.Minute {
		t.Errorf("sign-in timeout = %s, want a little more than the runners' %s", got, runnerDeadline)
	}
}

// qits-4997: the shared login's early warning is three days unless set, and 0 turns it off.
func TestLoginIssuesExpiryWarning(t *testing.T) {
	for val, want := range map[string]time.Duration{"": 72 * time.Hour, "72h": 72 * time.Hour, "P5D": 5 * 24 * time.Hour, "0": 0, "0s": 0} {
		t.Setenv("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_EXPIRY_WARNING", val)
		if got := FromEnv().Targets.LoginIssuesExpiryWarning; got != want {
			t.Errorf("%q reads %s, want %s", val, got, want)
		}
	}
}
