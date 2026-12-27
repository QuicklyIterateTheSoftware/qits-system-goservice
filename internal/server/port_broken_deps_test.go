package server_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

// brokenServer is the service with no docker CLI and a database that refuses every connection,
// with authentication off: every door passes its role check and its input checks and then meets a
// dependency that fails, which each must answer as an error rather than a 2xx.
func brokenServer(t *testing.T) string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(discard{}, nil))
	cfg := config.FromEnv()
	cfg.Environment = "dev"
	cfg.AuthRequired = false
	cfg.DockerBinary = filepath.Join(t.TempDir(), "no-docker-here")
	cfg.DockerTimeout = 2 * time.Second
	cfg.TerminalOriginDomain = "qits.example.test"
	cfg.Targets.DockerTimeout = time.Second

	poolCfg, err := pgxpool.ParseConfig("postgres://nobody:nothing@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	cli := dockercli.New(cfg.DockerBinary, cfg.DockerTimeout, log)
	q := store.New(pool)
	reg := runner.NewRegistry(cfg.Targets.ReconnectGrace, cfg.Targets.HeartbeatStaleAfter, cfg.Targets.DrainGrace, targets.NewDBDroppedStore(q), log)
	health := runner.NewHealthManager(reg, time.Second)
	docker := runner.NewDockerManager(reg, time.Second)
	execs := runner.NewExecManager(reg, time.Second)
	builds := runner.NewImageBuildManager(reg, time.Second)
	signIns := runner.NewSignInManager(reg, time.Second)
	addresses := runner.NewAddresses(cfg)
	pins := runner.NewPins(cfg)
	svc := targets.NewService(pool, cfg, reg, health, docker, execs, builds, signIns, addresses, pins,
		runner.NewInstallScript(addresses, pins), nil, nil, targets.NewEvents(nil, nil, log),
		targets.NewLoginIssues(q, cfg.Targets, nil, nil, log), log)
	sessions := terminal.NewSessions(cfg, cli, log)
	mux := http.NewServeMux()
	server.Register(mux, server.Deps{
		Config:    cfg,
		Reads:     reads.New(cli, 5000, 1<<20),
		Terminals: sessions,
		Targets:   svc,
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close()
		sessions.CloseAll()
		svc.Close()
	})
	return srv.URL
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func TestPortEveryDoorAnswersAFailingDependencyAsAnError(t *testing.T) {
	base := brokenServer(t)
	const (
		tid   = "6f1d3c55-8d0a-4f6e-9d43-0a4c1e2b7f10"
		lease = "0b5a8e2c-1d3f-4a6b-8c9d-2e4f6a8b0c1d"
		exec  = "9e8d7c6b-5a49-4382-a1b0-c9d8e7f6a5b4"
	)
	doors := []struct{ method, path, body string }{
		{"GET", "/system/api/overview", ""},
		{"GET", "/system/api/nodes/local/containers", ""},
		{"GET", "/system/api/nodes/local/containers/" + portContainer, ""},
		{"GET", "/system/api/nodes/local/containers/" + portContainer + "/logs", ""},
		{"GET", "/system/api/nodes/local/images", ""},
		{"GET", "/system/api/nodes/local/volumes", ""},
		{"GET", "/system/api/nodes/local/networks", ""},
		{"GET", "/system/api/swarm/nodes", ""},
		{"GET", "/system/api/swarm/nodes/" + portNode, ""},
		{"GET", "/system/api/swarm/nodes/" + portNode + "/tasks", ""},
		{"GET", "/system/api/swarm/services", ""},
		{"GET", "/system/api/swarm/services/dev-qits-ci", ""},
		{"GET", "/system/api/swarm/configs", ""},
		{"GET", "/system/api/swarm/configs/qits-edge-vhosts", ""},
		{"GET", "/system/api/swarm/secrets", ""},
		{"POST", "/system/api/terminals", `{"kind":"EXEC","container":"` + portContainer + `"}`},

		{"GET", "/system/api/targets", ""},
		{"POST", "/system/api/targets", `{"name":"lab"}`},
		{"GET", "/system/api/targets/capacity?slotType=WORKSPACE", ""},
		{"GET", "/system/api/targets/usage", ""},
		{"GET", "/system/api/targets/warm-images", ""},
		{"GET", "/system/api/targets/" + tid, ""},
		{"PATCH", "/system/api/targets/" + tid, `{"description":"x"}`},
		{"DELETE", "/system/api/targets/" + tid, ""},
		{"POST", "/system/api/targets/" + tid + "/registration-token", ""},
		{"POST", "/system/api/targets/" + tid + "/register", `{"capabilities":{}}`},
		{"POST", "/system/api/targets/" + tid + "/registration-check", `{"subject":"s"}`},
		{"POST", "/system/api/targets/" + tid + "/greenlight", ""},
		{"GET", "/system/api/targets/" + tid + "/health", ""},
		{"POST", "/system/api/targets/" + tid + "/healthcheck", ""},
		{"POST", "/system/api/targets/" + tid + "/login-check", ""},
		{"POST", "/system/api/targets/" + tid + "/node-mirror/reset", `{"mirror":"git"}`},
		{"POST", "/system/api/targets/" + tid + "/slots/recalculate", ""},
		{"POST", "/system/api/targets/" + tid + "/maintenance", `{}`},
		{"DELETE", "/system/api/targets/" + tid + "/maintenance", ""},
		{"GET", "/system/api/targets/" + tid + "/maintenance/schedules", ""},
		{"POST", "/system/api/targets/" + tid + "/maintenance/schedules", `{"days":["MON"],"start":"01:00","end":"02:00","zone":"UTC"}`},
		{"DELETE", "/system/api/targets/" + tid + "/maintenance/schedules/" + exec, ""},
		{"POST", "/system/api/targets/" + tid + "/sign-ins", `{"harness":"claude"}`},
		{"GET", "/system/api/targets/" + tid + "/docker/containers", ""},
		{"GET", "/system/api/targets/" + tid + "/docker/audit", ""},
		{"POST", "/system/api/targets/" + tid + "/docker/gc/images", `{}`},

		{"GET", "/system/api/leases", ""},
		{"POST", "/system/api/leases", `{"slotType":"WORKSPACE","ownerRef":"w","spec":{"image":"registry.qits.wohlben.eu/qits/workspace:1","project":"p-1"}}`},
		{"GET", "/system/api/leases/" + lease, ""},
		{"DELETE", "/system/api/leases/" + lease, ""},
		{"PUT", "/system/api/leases/" + lease + "/spec", `{"spec":{"image":"x"}}`},
		{"PUT", "/system/api/leases/" + lease + "/memory", `{"memoryMb":512}`},
		{"PUT", "/system/api/leases/" + lease + "/priority", `{"priority":1}`},
		{"POST", "/system/api/leases/" + lease + "/refresh", ""},
		{"GET", "/system/api/leases/" + lease + "/logs", ""},
		{"GET", "/system/api/leases/" + lease + "/log-page", ""},
		{"GET", "/system/api/leases/" + lease + "/execs", ""},
		{"POST", "/system/api/leases/" + lease + "/execs", `{"argv":["make"]}`},
		{"GET", "/system/api/leases/" + lease + "/execs/" + exec, ""},
		{"GET", "/system/api/leases/" + lease + "/execs/" + exec + "/log-page", ""},
		{"POST", "/system/api/leases/" + lease + "/execs/" + exec + "/cancel", ""},
		{"PUT", "/system/api/leases/" + lease + "/image-builds/b1", `{"image":"qits/x"}`},
		{"DELETE", "/system/api/leases/" + lease + "/image-builds/b1", ""},
		{"GET", "/system/api/release-preparer", ""},
		{"PUT", "/system/api/release-preparer", `{"spec":{"image":"x"}}`},
		{"DELETE", "/system/api/release-preparer", ""},
		{"GET", "/system/api/work-volumes", ""},
		{"PUT", "/system/api/work-volumes/rr-1", ""},
		{"DELETE", "/system/api/work-volumes/rr-1", ""},
		{"DELETE", "/system/api/work-volumes/qits-release/rr-1", ""},
	}
	for _, d := range doors {
		status, _, body := portDo(t, base, "", d.method, d.path, d.body)
		if status < 400 {
			t.Errorf("%s %s = %d with no docker and no database; body = %s", d.method, d.path, status, body)
		}
	}
	// The docker reads say the CLI is unavailable: a 503, not a 500.
	if status, _, body := portDo(t, base, "", "GET", "/system/api/overview", ""); status != 503 {
		t.Errorf("overview with no docker = %d %s, want 503", status, body)
	}
	// With no socket handler wired the terminal upgrade is a 503, and so is a socket for runners
	// that does not exist: it is simply not mounted.
	if status, _, _ := portDo(t, base, "", "GET", "/system/api/terminals/"+exec, "", "Upgrade", "websocket"); status != 503 {
		t.Errorf("terminal upgrade with no socket handler = %d, want 503", status)
	}
	if status, _, _ := portDo(t, base, "", "GET", "/system/targets/socket", ""); status != 404 {
		t.Errorf("runner socket with none wired = %d, want 404", status)
	}
	// The OpenAPI document and an empty health registry are mounted either way.
	if status, _, _ := portDo(t, base, "", "GET", "/system/q/openapi", ""); status != 200 {
		t.Errorf("openapi = %d, want 200", status)
	}
}
