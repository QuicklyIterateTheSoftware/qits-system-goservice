// qits-system-goservice: Go port of qits-system-service (qits-4040) with
// PostgreSQL persistence for restart-sensitive target state (dropped_at,
// login_issue_sighting) and toggle-gated HTTP + WebSocket cutover proxy.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-integrations-golib/telemetry"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	"qits.wohlben.eu/qits-integrations-golib/tlsserve"
	"qits.wohlben.eu/qits-integrations-golib/toggles"
	"qits.wohlben.eu/qits-system-goservice/internal/bus"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/ingress"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
	"qits.wohlben.eu/qits-system-goservice/internal/upstream"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

const Publisher = "qits-system-goservice"

func main() {
	os.Exit(start())
}

func start() int {
	// Ignore SIGHUP so PTY child teardown never kills the service when running as PID 1.
	signal.Ignore(syscall.SIGHUP)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "qits-system-goservice stopped: %v\n", err)
		slog.Error("qits-system-goservice stopped", "error", err)
		return 1
	}
	return 0
}

func run(ctx context.Context) error {
	cfg := config.FromEnv()

	tokens, err := auth.FromEnv()
	if err != nil {
		return err
	}
	certificate, err := certificateFromEnv(tokens)
	if err != nil {
		return err
	}

	shutdownTel, err := telemetry.Setup(ctx, telemetry.Options{Tokens: tokens})
	switch {
	case errors.Is(err, telemetry.ErrNoEndpoint):
		shutdownTel = func(context.Context) error { return nil }
	case err != nil:
		return err
	}
	defer func() { _ = shutdownTel(context.Background()) }()

	log := telemetry.Logger(cfg.AppName)
	slog.SetDefault(log)

	// --- Primary PostgreSQL DB + Migrations ---
	pool, err := db.OpenFromEnv(ctx)
	if err != nil {
		return fmt.Errorf("open primary db: %w", err)
	}
	defer pool.Close()

	if _, err := migrations.Apply(ctx, pool); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}

	// --- Eventstream DB (optional when dark) ---
	var esdb *db.Pool
	if cfg.EventstreamEnabled {
		if esCfg, cerr := db.ConfigFromPrefix("QITS_RESOURCE_EVENTSTREAM"); cerr == nil {
			if p, oerr := db.Open(ctx, esCfg); oerr == nil {
				esdb = p
				defer esdb.Close()
				if aerr := migrations.AdoptV1(ctx, esdb, eventstream.Migrations, "public.outbox_event"); aerr != nil {
					log.Warn("eventstream schema adoption failed", "error", aerr)
				}
				if _, merr := db.Migrate(ctx, esdb, eventstream.Migrations, db.MigrateOptions{}); merr != nil {
					log.Warn("eventstream migrations failed", "error", merr)
				}
			} else {
				log.Warn("failed opening eventstream db", "error", oerr)
			}
		}
	}

	// --- Local Docker CLI & Terminal Sessions ---
	dcli := dockercli.New(cfg.DockerBinary, cfg.DockerTimeout, log)
	if err := dcli.WriteCredentials(cfg.GlancesImageRepo, cfg.IdpClientID, cfg.IdpClientSecret); err != nil {
		log.Warn("could not write docker registry credentials", "error", err)
	}
	reader := reads.New(dcli, 5000, 1048576)
	termSessions := terminal.NewSessions(cfg, dcli, log)
	defer termSessions.CloseAll()
	termSocket := terminal.NewSocketHandler(termSessions, cfg.TerminalOriginDomain, 5*time.Second, log)

	// --- Peer Clients (IdP, Projects, Egress, Toggles) ---
	var bearerSource peers.BearerSource
	if tokens != nil {
		bearerSource = func(c context.Context) (string, error) {
			tok, err := tokens.Token(c)
			if err != nil {
				return "", err
			}
			return "Bearer " + tok, nil
		}
	}
	commissioner := peers.NewCommissioner(cfg.IdpURL, cfg.IdpClientID, cfg.IdpClientSecret, nil, log)
	projectsClient := peers.NewProjectsClient(cfg.Targets.ProjectsURL, bearerSource, nil, log)
	egressClient := peers.NewEgressClient(cfg.Targets.EgressURL, bearerSource, nil, log)

	var toggleClient *toggles.Client
	if cfg.ToggleSlug != "" && cfg.TogglesURL != "" {
		toggleClient, err = toggles.New(toggles.Options{
			URL:        cfg.TogglesURL,
			Tokens:     tokens,
			HTTP:       httpx.NewClient(nil),
			OnBehalfOf: func(ctx context.Context) string { return httpx.From(ctx).OnBehalfOf },
			Logger:     log,
		})
		if err != nil {
			return err
		}
	}
	proxy, err := upstream.New(cfg.JavaOrigin, toggleClient, cfg.ToggleSlug, cfg.DefaultUseGo, log)
	if err != nil {
		return err
	}

	// --- Targets & Runner Control Plane ---
	q := store.New(pool.Pool)
	droppedStore := targets.NewDBDroppedStore(q)
	registry := runner.NewRegistry(
		cfg.Targets.ReconnectGrace,
		cfg.Targets.HeartbeatStaleAfter,
		cfg.Targets.DrainGrace,
		droppedStore,
		log,
	)
	healthMgr := runner.NewHealthManager(registry, cfg.Targets.HealthTimeout)
	dockerMgr := runner.NewDockerManager(registry, cfg.Targets.DockerTimeout)
	execMgr := runner.NewExecManager(registry, cfg.Targets.ExecTimeout)
	signInMgr := runner.NewSignInManager(registry, cfg.Targets.SignInTimeout)
	addresses := runner.NewAddresses(cfg)
	pins := runner.NewPins(cfg)
	installScript := runner.NewInstallScript(addresses, pins)

	var esBus *eventstream.Bus
	var outbox targets.Outbox
	eventsPub := targets.NewEvents(nil, projectsClient, log)
	loginIssues := targets.NewLoginIssues(q, cfg.Targets, projectsClient, egressClient, log)

	// Wire eventstream bus after targets service so listeners can invoke targetSvc.
	targetSvc := targets.NewService(
		pool.Pool, cfg, registry, healthMgr, dockerMgr, execMgr, signInMgr,
		addresses, pins, installScript, commissioner, projectsClient, eventsPub, loginIssues, log,
	)
	defer targetSvc.Close()

	if esdb != nil && cfg.EventstreamEnabled {
		listeners := bus.Listeners(bus.Deps{
			Targets:     targetSvc,
			Certificate: certificate,
			Log:         log,
		})
		esBus, err = eventstream.New(eventstream.Options{
			Tokens:        tokens,
			Client:        httpx.NewClient(nil),
			DB:            esdb,
			Causation:     func(ctx context.Context) string { return httpx.From(ctx).CausationID },
			WithCausation: httpx.WithCausation,
			OnBehalfOf:    func(ctx context.Context) string { return httpx.From(ctx).OnBehalfOf },
			Logger:        telemetry.Logger("eventstream"),
			Publisher:     Publisher,
			Listeners:     listeners,
		})
		if err != nil {
			log.Warn("failed creating eventstream bus", "error", err)
		} else {
			outbox = targets.EventstreamOutbox{Inner: esBus}
			_ = outbox
			// Rebuild eventsPub with live outbox on targetSvc
			eventsPub.SetOutbox(targets.EventstreamOutbox{Inner: esBus})
			go esBus.Run(ctx)
		}
	}

	runnerSocket := runner.NewSocketHandler(registry, healthMgr, dockerMgr, execMgr, signInMgr, targetSvc, log)

	// Startup tasks (only when Go owns the workload).
	if proxy == nil || proxy.UseGo(ctx) {
		termSessions.BootSweep(ctx)
		targetSvc.RecalculateAllTargets(ctx)
	}

	// --- Background schedulers (each checks proxy.UseGo(ctx) before acting) ---
	startTicker := func(interval time.Duration, fn func(context.Context)) {
		if interval <= 0 {
			return
		}
		go func() {
			t := time.NewTicker(interval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if proxy != nil && !proxy.UseGo(ctx) {
						continue
					}
					fn(ctx)
				}
			}
		}()
	}

	startTicker(cfg.Targets.HeartbeatInterval, func(_ context.Context) { registry.HeartbeatTick(time.Now().UTC()) })
	startTicker(cfg.Targets.EstateInterval, func(c context.Context) { targetSvc.EstateTick(c) })
	startTicker(cfg.Targets.EndingCheckInterval, func(c context.Context) { targetSvc.EndingDeadlineTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.OfflineInterval, func(c context.Context) { targetSvc.OfflineTargetsTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.MaintenanceInterval, func(c context.Context) { targetSvc.MaintenanceTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.LeaseRetentionInterval, func(c context.Context) { targetSvc.RetentionTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.HealthInterval, func(c context.Context) { targetSvc.HealthTick(c) })
	startTicker(cfg.Targets.CommissionInterval, func(c context.Context) { targetSvc.CommissionReconcileTick(c) })
	startTicker(cfg.Targets.ReleasePreparerInterval, func(c context.Context) { targetSvc.ReconcileReleasePreparers(c) })
	startTicker(cfg.Targets.LoginIssuesInterval, func(c context.Context) {
		_ = loginIssues.Sweep(c, time.Now().UTC(), registry.Connected)
	})
	startTicker(15*time.Second, func(_ context.Context) { termSessions.Reap(time.Now().UTC()) })

	// --- HTTP + Direct Ingress + Toggle Cutover Proxy ---
	var probes health.Registry
	probes.AddReadiness("database", pool.Ping)
	if esdb != nil {
		probes.AddReadiness("eventstream database", esdb.Ping)
	}

	validator := auth.NewValidator()
	srv := server.New(server.Deps{
		Config:         cfg,
		Auth:           validator,
		Reads:          reader,
		Terminals:      termSessions,
		TerminalSocket: termSocket,
		Targets:        targetSvc,
		RunnerSocket:   runnerSocket,
		Probes:         &probes,
		Log:            log,
	})

	// Wrap application routes with cutover toggle proxy (keeping /system/q/health* always native).
	rootHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, hp := range ingress.HealthPaths {
			if r.URL.Path == hp {
				srv.ServeHTTP(w, r)
				return
			}
		}
		if proxy == nil || proxy.UseGo(r.Context()) {
			srv.ServeHTTP(w, r)
			return
		}
		proxy.Forward(w, r)
	})

	var handler http.Handler = httpx.Middleware(rootHandler)
	if certificate != nil {
		o := ingress.Options{CORS: cfg.IngressCORS, Domain: cfg.Domain}
		if cfg.IngressAuth && cfg.AuthRequired {
			o.Gate = &auth.Normalizer{Validator: validator, Client: tokens, Domain: cfg.Domain, Log: log}
			if tokens != nil && cfg.Domain != "" {
				o.Session = &auth.SessionGate{
					Client: tokens,
					Domain: cfg.Domain,
					Paths:  ingress.SessionPaths,
					Log:    log,
				}
			}
		}
		handler = ingress.Wrap(handler, o)
	}

	plain, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.HTTPPort))
	if err != nil {
		return err
	}
	opts := tlsserve.Options{
		PlainListener: plain,
		Log:           log,
		Linger:        30 * time.Second,
		ShutdownDelay: -1,
	}
	var secure net.Addr
	if certificate != nil {
		go certificate.Run(ctx)
		tl, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.HTTPSPort))
		if err != nil {
			_ = plain.Close()
			return err
		}
		opts.Source, opts.TLSListener, opts.ShutdownDelay, secure = certificate, tl, cfg.ShutdownDelay, tl.Addr()
	}
	log.Info("qits-system-goservice listening",
		"addr", plain.Addr().String(),
		"tls", secure != nil,
		"javaProxy", proxy != nil && proxy.Enabled(),
		"toggleSlug", cfg.ToggleSlug)
	return tlsserve.Serve(ctx, handler, opts)
}

func certificateFromEnv(tokens tlscert.TokenSource) (*tlscert.Holder, error) {
	if strings.TrimSpace(os.Getenv(tlscert.EnvCertFile)) == "" && strings.TrimSpace(os.Getenv(tlscert.EnvKeyFile)) == "" {
		return nil, nil
	}
	return tlscert.New(tlscert.Options{Tokens: tokens})
}
