package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// TokenValidationBootstrapIT's refusal and role paths, against the server's own bearer check with
// no ingress normalizer in front: the server validates a bearer itself, answers 401 for one it
// refuses, 503 when it cannot ask the identity provider, and 403 for a role outside the door.

func bareServer(t *testing.T, validator *auth.Validator) string {
	t.Helper()
	fd := testkit.NewFakeDocker(t)
	cfg := config.FromEnv()
	cfg.Environment = "dev"
	cfg.AuthRequired = true
	cfg.TerminalOriginDomain = "qits.wohlben.eu"
	cli := dockercli.New(fd.BinaryPath, 5*time.Second, nil)
	sessions := terminal.NewSessions(cfg, cli, nil)
	reg := runner.NewRegistry(time.Second, time.Minute, time.Second, nil, nil)
	srv := httptest.NewServer(server.New(server.Deps{
		Config:         cfg,
		Auth:           validator,
		Reads:          reads.New(cli, 5000, 1<<20),
		Terminals:      sessions,
		TerminalSocket: terminal.NewSocketHandler(sessions, cfg.TerminalOriginDomain, time.Second, nil),
		RunnerSocket:   runner.NewSocketHandler(reg, nil, nil, nil, nil, nil, nil),
	}))
	t.Cleanup(func() {
		srv.Close()
		sessions.CloseAll()
	})
	return srv.URL
}

func TestPortTokenValidationRefusalsAndRoles(t *testing.T) {
	idp := testkit.NewIdp(t)
	stranger := testkit.NewIdp(t)
	base := bareServer(t, idp.Validator())
	overview := "/system/api/overview"

	for _, c := range []struct {
		name   string
		auth   string
		extra  []string
		status int
		msg    string
	}{
		{"no bearer", "", nil, 401, "authentication required"},
		{"a malformed bearer", "Bearer not-a-jwt", nil, 401, "invalid bearer token"},
		{"a stranger's token", "Bearer " + stranger.MintSub(t, "peer", "qits:system"), nil, 401, "invalid bearer token"},
		{"a platform peer's token", "Bearer " + idp.MintSub(t, "dev-qits-orchestrator", "qits:system"), nil, 200, ""},
		{"a role this service never heard of", "Bearer " + idp.MintSub(t, "someone", "qits:reader"), nil, 403, "insufficient roles"},
		{"a basic credential is no bearer", "Basic dXNlcjpwYXNz", nil, 401, "authentication required"},
		{"a user header without roles", "", []string{"X-Qits-User", "someone"}, 403, "insufficient roles"},
		{"roles the ingress settled", "", []string{"X-Qits-User", "someone", "X-Qits-Roles", "qits:agent"}, 200, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, _, body := portDo(t, base, c.auth, "GET", overview, "", c.extra...)
			if status != c.status || !strings.Contains(body, c.msg) {
				t.Errorf("= %d %s, want %d %q", status, body, c.status, c.msg)
			}
		})
	}

	t.Run("the bearer that reads the machine is refused a shell on it", func(t *testing.T) {
		peer := "Bearer " + idp.MintSub(t, "dev-qits-orchestrator", "qits:system")
		status, _, _ := portDo(t, base, peer, "GET", "/system/api/terminals/00000000-0000-4000-8000-000000000001", "", "Upgrade", "websocket")
		if status != 403 {
			t.Errorf("terminal upgrade = %d, want 403", status)
		}
		// Reading a terminal's metadata is still a read.
		if status, _, _ := portDo(t, base, peer, "GET", "/system/api/terminals/00000000-0000-4000-8000-000000000001", ""); status != 404 {
			t.Errorf("terminal read = %d, want 404", status)
		}
	})

	t.Run("the runner socket checks its bearer before the socket does", func(t *testing.T) {
		if status, _, body := portDo(t, base, "Bearer not-a-jwt", "GET", "/system/targets/socket", ""); status != 401 || !strings.Contains(body, "invalid bearer token") {
			t.Errorf("malformed = %d %s", status, body)
		}
		if status, _, _ := portDo(t, base, "", "GET", "/system/targets/socket", ""); status != 401 {
			t.Errorf("no bearer = %d, want 401", status)
		}
		agent := "Bearer " + idp.MintSub(t, "dyn-agent", "qits:agent")
		if status, _, _ := portDo(t, base, agent, "GET", "/system/targets/socket", ""); status != 403 {
			t.Errorf("an agent = %d, want 403: the claims reached the socket and it refused the role", status)
		}
	})
}

func TestPortAnUnreachableIdentityProviderIsA503(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	base := bareServer(t, &auth.Validator{IdpURL: url + "/idp", Client: &http.Client{Timeout: time.Second}})
	for _, path := range []string{"/system/api/overview", "/system/targets/socket"} {
		status, _, body := portDo(t, base, "Bearer some.jwt.value", "GET", path, "")
		if status != 503 || !strings.Contains(body, "cannot check the bearer now") {
			t.Errorf("%s = %d %s, want 503", path, status, body)
		}
	}
}
