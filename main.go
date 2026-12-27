// qits-system-goservice: Go implementation of qits-system (qits-4040) with
// PostgreSQL persistence for restart-sensitive target state (dropped_at,
// login_issue_sighting).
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

	"go.opentelemetry.io/otel"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-integrations-golib/telemetry"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	"qits.wohlben.eu/qits-integrations-golib/tlsserve"
	"qits.wohlben.eu/qits-system-goservice/internal/bus"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/containermem"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/ingress"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

const Publisher = "qits-system-goservice"

func main() {
	os.Exit(start(nil))
}

// start and run report the addresses they listen on to listening, unless it is nil.
func start(listening func(plain, secure net.Addr)) int {
	// Ignore SIGHUP so PTY child teardown never kills the service when running as PID 1.
	signal.Ignore(syscall.SIGHUP)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, listening); err != nil {
		fmt.Fprintf(os.Stderr, "qits-system-goservice stopped: %v\n", err)
		slog.Error("qits-system-goservice stopped", "error", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, listening func(plain, secure net.Addr)) error {
	cfg := config.FromEnv()
	if err := cfg.ValidateSlotImages(); err != nil {
		return err
	}
	if err := cfg.ValidateGoModulePrefix(); err != nil {
		return err
	}
	pins := runner.NewPins(cfg)
	if err := pins.Validate(); err != nil {
		return err
	}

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

	// --- Peer Clients (IdP, Projects, Egress, Onboarding, Artifacts) ---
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
	onboardingClient := peers.NewOnboardingClient(cfg.Targets.OnboardingURL, bearerSource, nil, log)
	artifactsClient := peers.NewArtifactsClient(cfg.Targets.ArtifactsURL, bearerSource, nil, log)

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
	imageBuildMgr := runner.NewImageBuildManager(registry, cfg.Targets.ExecStartTimeout)
	signInMgr := runner.NewSignInManager(registry, cfg.Targets.SignInTimeout)
	addresses := runner.NewAddresses(cfg)
	installScript := runner.NewInstallScript(addresses, pins)

	var esBus *eventstream.Bus
	var outbox targets.Outbox
	eventsPub := targets.NewEvents(nil, projectsClient, log)
	loginIssues := targets.NewLoginIssues(q, cfg.Targets, projectsClient, egressClient, log)

	// Wire eventstream bus after targets service so listeners can invoke targetSvc.
	targetSvc := targets.NewService(
		pool.Pool, cfg, registry, healthMgr, dockerMgr, execMgr, imageBuildMgr, signInMgr,
		addresses, pins, installScript, commissioner, projectsClient, eventsPub, loginIssues, log,
	)
	defer targetSvc.Close()
	targetSvc.SetOnboarding(onboardingClient)
	targetSvc.SetImageTags(artifactsClient)

	if esdb != nil && cfg.EventstreamEnabled {
		// esBus is assigned below; the listeners only call CaughtUp once the bus runs.
		listeners := bus.Listeners(bus.Deps{
			Targets:     targetSvc,
			Certificate: certificate,
			Log:         log,
			CaughtUp: func(c context.Context) error {
				if esBus == nil {
					return errors.New("eventstream bus not wired yet")
				}
				return esBus.Ready(c)
			},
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

	runnerSocket := runner.NewSocketHandler(registry, healthMgr, dockerMgr, execMgr, imageBuildMgr, signInMgr, targetSvc, log)

	// Startup tasks.
	termSessions.BootSweep(ctx)
	targetSvc.RecalculateAllTargets(ctx)

	// --- Background schedulers ---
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
					fn(ctx)
				}
			}
		}()
	}

	startTicker(cfg.Targets.HeartbeatInterval, func(_ context.Context) { registry.HeartbeatTick(time.Now().UTC()) })
	startTicker(cfg.Targets.EstateInterval, func(c context.Context) { targetSvc.EstateTick(c) })
	if esBus != nil {
		// Releases queued while the warm-images consumer caught up move to warm_image once it has
		// reached the head of the log (qits-4286), even when no further release arrives to do it.
		startTicker(cfg.Targets.EstateInterval, func(c context.Context) {
			if esBus.Ready(c) != nil {
				return
			}
			if _, err := targetSvc.FlushWarmReleases(c); err != nil {
				log.Warn("moving queued warm image releases failed", "error", err)
			}
		})
	}
	startTicker(cfg.Targets.EndingCheckInterval, func(c context.Context) { targetSvc.EndingDeadlineTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.OfflineInterval, func(c context.Context) { targetSvc.OfflineTargetsTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.MaintenanceInterval, func(c context.Context) { targetSvc.MaintenanceTick(c, time.Now().UTC()) })
	go targetSvc.RunImagesInUse(ctx, cfg.Targets.ImagesInUseInterval)
	startTicker(cfg.Targets.LeaseRetentionInterval, func(c context.Context) { targetSvc.RetentionTick(c, time.Now().UTC()) })
	startTicker(cfg.Targets.HealthInterval, func(c context.Context) { targetSvc.HealthTick(c) })
	startTicker(targets.ResetLookInterval, func(c context.Context) { targetSvc.ResetTick(c) })
	startTicker(cfg.Targets.CommissionInterval, func(c context.Context) { targetSvc.CommissionReconcileTick(c) })
	startTicker(cfg.Targets.ReleasePreparerInterval, func(c context.Context) { targetSvc.ReconcileReleasePreparers(c) })
	startTicker(cfg.Targets.LoginIssuesInterval, func(c context.Context) {
		_ = loginIssues.Sweep(c, time.Now().UTC(), registry.Connected, registry.RenewsSignIn)
	})
	startTicker(15*time.Second, func(_ context.Context) { termSessions.Reap(time.Now().UTC()) })

	// Every service container's memory (qits-3830): read from the host's
	// cgroup tree and exported as each service's own container.memory.*.
	if cfg.TelemetryEnabled && cfg.ContainerMemoryInterval > 0 {
		if exp, err := containermem.NewExporter(ctx, cfg.TelemetryURL, tokens); err == nil {
			sampler := &containermem.Sampler{Docker: dcli, Exporter: exp, Root: cfg.HostCgroup, Log: log}
			log.Info("sampling service container memory", "cgroup", cfg.HostCgroup, "interval", cfg.ContainerMemoryInterval)
			startTicker(cfg.ContainerMemoryInterval, func(c context.Context) {
				if _, err := sampler.Tick(c); err != nil {
					log.Warn("container memory look failed", "error", err)
				}
			})
		} else if !errors.Is(err, telemetry.ErrNoEndpoint) {
			log.Warn("container memory export unavailable", "error", err)
		}
	}

	// Every target's disk as gauges (qits-4266): history in qits-observability, and what the
	// metric rules in .config/qits/observability.yml warn on. A no-op meter without telemetry.
	if _, err := targetSvc.RegisterStorageGauges(otel.Meter("qits-system-go/targets"), nil); err != nil {
		log.Warn("target storage gauges unavailable", "error", err)
	}
	// Every target's load beside its CPU use (qits-4386).
	if _, err := targetSvc.RegisterCPUGauges(otel.Meter("qits-system-go/targets"), nil); err != nil {
		log.Warn("target CPU gauges unavailable", "error", err)
	}

	// --- HTTP + Direct Ingress ---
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

	var handler http.Handler = httpx.Middleware(srv)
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
		"tls", secure != nil)
	if listening != nil {
		listening(plain.Addr(), secure)
	}
	return tlsserve.Serve(ctx, handler, opts)
}

func certificateFromEnv(tokens tlscert.TokenSource) (*tlscert.Holder, error) {
	if strings.TrimSpace(os.Getenv(tlscert.EnvCertFile)) == "" && strings.TrimSpace(os.Getenv(tlscert.EnvKeyFile)) == "" {
		return nil, nil
	}
	return tlscert.New(tlscert.Options{Tokens: tokens})
}
