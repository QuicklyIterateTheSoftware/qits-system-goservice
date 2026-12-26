// Package config loads runtime configuration for qits-system-goservice from
// environment variables, matching the defaults of qits-system-service.
package config

import (
	_ "embed"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Pinned platform images. The runner and mirror-node pins live in
// Dockerfile.pins so that qits-maintenance bumps them (qits-3983); the values
// below are parsed from that embedded file. The runner's line decides its image name and version
// together (qits-4816); the Go runner, qits/qits-system-runner-go, is the only one since the Java
// runner was archived (qits-4294). The mirror's line decides both too (qits-5049).
var (
	PinnedSystemRunnerImage, PinnedSystemRunnerVersion  = mustPin("SYSTEM_RUNNER")
	PinnedMirrorNodeImage, PinnedMirrorNodeImageVersion = mustPin("MIRROR_NODE")
)

// The slot image packages a repository releases (qits-4309). Every slot image name this service
// is configured with must be one of them, or sit under one of the released directories; a name
// no release produces is refused at startup (ValidateSlotImages) instead of quietly pinning,
// probing or warming an image that never exists. The list is fixed in code on purpose: startup
// never asks the registry, so a registry outage cannot stop the service.
const (
	// WorkspaceImagePackage is released by qits-workspace-godaemon. It is the image of every
	// WORKSPACE lease.
	WorkspaceImagePackage = "qits/workspace"
	// BuildImagesDirectory holds the release step images qits-build-images-oci releases
	// (qits/build-images/release-tools, ...), which RELEASE and IMAGE_BUILD leases run.
	BuildImagesDirectory = "qits/build-images"
)

// ReleasedSlotImages are the released slot image packages, each with the repository that
// releases it.
var ReleasedSlotImages = map[string]string{
	WorkspaceImagePackage: "qits-workspace-godaemon",
}

// ReleasedSlotImageDirectories are the released directories of slot images: every package
// below one is released, by the repository named.
var ReleasedSlotImageDirectories = map[string]string{
	BuildImagesDirectory: "qits-build-images-oci",
}

//go:embed Dockerfile.pins
var dockerfilePins string

func mustPin(name string) (image, tag string) {
	image, tag, err := parsePin(dockerfilePins, name)
	if err != nil {
		panic("config: " + err.Error())
	}
	return image, tag
}

// parsePin returns the image, without its registry host, and the tag of the
// `ARG <name>=<registry>/<image>:<tag>` line in text.
func parsePin(text, name string) (image, tag string, err error) {
	prefix := "ARG " + name + "="
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		val := strings.TrimPrefix(line, prefix)
		i := strings.LastIndex(val, ":")
		if i < 0 || strings.TrimSpace(val[i+1:]) == "" {
			return "", "", fmt.Errorf("pin %s in Dockerfile.pins has no tag", name)
		}
		return slotImageRepository(val[:i]), strings.TrimSpace(val[i+1:]), nil
	}
	return "", "", fmt.Errorf("pin %s missing from Dockerfile.pins", name)
}

// Config holds all runtime settings for qits-system-goservice.
type Config struct {
	AppName     string
	Environment string
	Domain      string
	// GoPrefix is QITS_GO_MODULE_PREFIX, nil when unset: the prefix the sources' go.mod files
	// carry, on a platform of another domain than theirs (qits-4823). Read it through
	// GoModulePrefix.
	GoPrefix  *string
	HTTPPort  int
	HTTPSPort int

	// Database & eventstream
	DatabaseURL            string
	EventstreamDatabaseURL string
	EventsURL              string
	EventstreamEnabled     bool

	// IdP / Auth
	IdpURL          string
	IdpClientID     string
	IdpClientSecret string
	AuthRequired    bool

	// Certificates (memory TLS reload)
	CertificatesURL string

	// Ingress, shutdown & telemetry
	IngressAuth      bool
	IngressCORS      bool
	ShutdownDelay    time.Duration
	TelemetryEnabled bool
	TelemetryURL     string

	// Every service container's memory, read from the host's cgroup tree (qits-3830).
	ContainerMemoryInterval time.Duration
	HostCgroup              string

	// Local Docker & Glances terminals
	DockerBinary           string
	DockerTimeout          time.Duration
	GlancesImageRepo       string
	GlancesImageTag        string
	TerminalOwner          string
	TerminalOriginDomain   string
	TerminalMaxSessions    int
	TerminalIdleTimeout    time.Duration
	TerminalLingerTimeout  time.Duration
	TerminalReplayBytes    int
	TerminalWriteQueueSize int
	TerminalCloseTimeout   time.Duration

	// Targets control plane
	Targets TargetsConfig
}

// TargetsConfig holds target-control-plane settings matching TargetsConfig.java.
type TargetsConfig struct {
	// Pin & upgrade
	RunnerPin      string
	RunnerRegistry string
	RunnerImage    string

	// Timing
	ReconnectGrace       time.Duration
	HealthInterval       time.Duration
	HealthTimeout        time.Duration
	HealthStartupDelay   time.Duration
	EstateInterval       time.Duration
	DockerTimeout        time.Duration
	ExecTimeout          time.Duration
	ExecStartTimeout     time.Duration
	SignInTimeout        time.Duration
	CommissionInterval   time.Duration
	HeartbeatInterval    time.Duration
	HeartbeatStaleAfter  time.Duration
	DrainGrace           time.Duration
	UsagePublishInterval time.Duration
	// UsageHeartbeatInterval: a target's TargetUsageChanged is published at least this often
	// even when nothing moved (qits-4266), so the events log holds a history of every target's
	// disk with no gap longer than this.
	UsageHeartbeatInterval time.Duration

	// Leases deadlines & retention
	EndingNudgeAfter    time.Duration
	EndingDeadline      time.Duration
	EndingCheckInterval time.Duration
	AbsentDeadline      time.Duration
	GrantedDeadline     time.Duration
	// AdhocReportGrace: a claimed ADHOC lease ends when its holder's CLI reported nothing for this
	// long (qits-4754). A laptop that sleeps does not report.
	AdhocReportGrace time.Duration
	LeaseRetention   time.Duration
	// AgentLeaseRetention is LeaseRetention for the WORKSPACE and ADHOC leases, which are renewed
	// many times a day (qits-4851).
	AgentLeaseRetention    time.Duration
	LeaseRetentionInterval time.Duration
	LeaseRetentionBatch    int
	LeaseExecRetention     time.Duration
	LeaseExecKeepPerLease  int
	LeaseExecRetentionInt  time.Duration
	LeaseExecBatch         int

	// Offline targets
	OfflineGrace    time.Duration
	OfflineInterval time.Duration

	// MaintenanceInterval is how often the targets' maintenance windows are swept (qits-3705): a
	// window's start and end announced, an END window's leases ended, an ad hoc window past its end
	// cleared. Placement and the reads never wait for it.
	MaintenanceInterval time.Duration

	// Memory & release
	NodeMemoryReserve       string
	ReleaseIdleMemory       string
	ReleaseCheckoutMemory   string
	ReleaseImageBuildMemory int
	ReleaseProvisionGrace   time.Duration
	ReleaseKeepGrace        time.Duration
	ReleaseEstimateRequests int
	ReleaseEstimatePct      int
	ReleaseCoresPerBuild    int
	ReleasePreparerInterval time.Duration
	MirrorNodeImage         string
	MirrorNodeImageVersion  string
	SlotImages              []string
	WorkspaceImage          string
	WorkspaceImageVersion   string
	WarmImagePackages       map[string][]string // packageName -> the slot types it warms
	// ProbeImageFallback is the login probe's image while no warm image and no lease names one:
	// only a configured version, never a default. A fresh platform has released no qits/workspace,
	// so any version written here would name an image it does not have (qits-4813).
	ProbeImageFallback string

	// External peers for targets
	ProjectsURL string
	EgressURL   string
	// OnboardingURL is qits-onboarding's private base (QITS_ONBOARDING_URL, default
	// https://onboarding.qits.<domain>/onboarding): every install line mints a TARGET token there
	// (qits-4232). OnboardingPublicBase is the public one-line script the line pipes
	// (QITS_ONBOARDING_PUBLIC_BASE, default https://public.qits.<domain>/onboarding).
	OnboardingURL        string
	OnboardingPublicBase string
	// ArtifactsURL is qits-artifacts' private base (QITS_ARTIFACTS_URL, default
	// https://registry.qits.<domain>/artifacts): a target's runner image is pinned only to a tag
	// it holds (qits-4786).
	ArtifactsURL string
	// WorkspacesURL is qits-workspaces' private base (QITS_WORKSPACES_URL, default
	// https://workspaces.qits.<domain>/workspaces): the claims and reports of the ADHOC leases it
	// keeps are forwarded there. It goes when the ADHOC slot type goes (qits-5350).
	WorkspacesURL          string
	LoginIssuesEnabled     bool
	LoginIssuesConfirm     time.Duration
	LoginIssuesRecheck     time.Duration
	LoginIssuesProjectSlug string
	LoginIssuesInterval    time.Duration
	// LoginIssuesExpiryWarning is how long before the shared claude login's refreshExpiresAt its
	// issue is filed (qits-4997); 0 files none before the login fails.
	LoginIssuesExpiryWarning time.Duration
}

// FromEnv constructs Config from environment variables with platform defaults.
func FromEnv() Config {
	env := envOr("QITS_ENVIRONMENT", "dev")
	domain := strings.TrimSpace(os.Getenv("QITS_DOMAIN"))
	appName := envOr("QITS_APPLICATION_NAME", "qits-system")

	idpURL := strings.TrimSpace(os.Getenv("QITS_RESOURCE_IDP_URL"))
	if idpURL == "" {
		idpURL = strings.TrimSpace(os.Getenv("QITS_IDP_URL"))
	}
	if idpURL == "" && domain != "" {
		idpURL = fmt.Sprintf("https://idp.qits.%s/idp", domain)
	}

	eventsURL := strings.TrimSpace(os.Getenv("QITS_EVENTS_URL"))
	if eventsURL == "" && domain != "" {
		eventsURL = fmt.Sprintf("https://events.qits.%s/events", domain)
	}

	certsURL := strings.TrimSpace(os.Getenv("QITS_CERTIFICATES_URL"))
	if certsURL == "" && domain != "" {
		certsURL = fmt.Sprintf("https://certificates.qits.%s", domain)
	}

	projectsURL := strings.TrimSpace(os.Getenv("QITS_PROJECTS_URL"))
	if projectsURL == "" && domain != "" {
		projectsURL = fmt.Sprintf("https://projects.qits.%s/projects", domain)
	}

	egressURL := strings.TrimSpace(os.Getenv("QITS_EGRESS_URL"))
	if egressURL == "" && domain != "" {
		egressURL = fmt.Sprintf("https://egress.qits.%s/egress", domain)
	}
	onboardingURL := strings.TrimSpace(os.Getenv("QITS_ONBOARDING_URL"))
	if onboardingURL == "" && domain != "" {
		onboardingURL = fmt.Sprintf("https://onboarding.qits.%s/onboarding", domain)
	}
	artifactsURL := strings.TrimSpace(os.Getenv("QITS_ARTIFACTS_URL"))
	if artifactsURL == "" && domain != "" {
		artifactsURL = fmt.Sprintf("https://registry.qits.%s/artifacts", domain)
	}
	workspacesURL := strings.TrimSpace(os.Getenv("QITS_WORKSPACES_URL"))
	if workspacesURL == "" && domain != "" {
		workspacesURL = fmt.Sprintf("https://workspaces.qits.%s/workspaces", domain)
	}
	onboardingPublicBase := strings.TrimRight(strings.TrimSpace(os.Getenv("QITS_ONBOARDING_PUBLIC_BASE")), "/")
	if onboardingPublicBase == "" && domain != "" {
		onboardingPublicBase = fmt.Sprintf("https://public.qits.%s/onboarding", domain)
	}

	telemetryURL := strings.TrimSpace(os.Getenv("QITS_TELEMETRY_ENDPOINT"))
	if telemetryURL == "" && domain != "" {
		telemetryURL = fmt.Sprintf("https://observability.qits.%s/observability/api/otel", domain)
	}

	glancesRepo := strings.TrimSpace(os.Getenv("QITS_SYSTEM_GLANCES_IMAGE_REPO"))
	if glancesRepo == "" && domain != "" {
		glancesRepo = fmt.Sprintf("registry.qits.%s/hub/nicolargo/glances", domain)
	}

	originDomain := strings.TrimSpace(os.Getenv("QITS_SYSTEM_TERMINALS_ORIGIN_DOMAIN"))
	if originDomain == "" && domain != "" {
		originDomain = "qits." + domain
	}

	runnerRegistry := strings.TrimSpace(os.Getenv("QITS_SYSTEM_TARGETS_RUNNER_REGISTRY"))
	if runnerRegistry == "" && domain != "" {
		runnerRegistry = "registry.qits." + domain
	}

	slotImages := []string{"qits/"}
	if raw := strings.TrimSpace(os.Getenv("QITS_SYSTEM_TARGETS_SLOT_IMAGES")); raw != "" {
		slotImages = splitCSV(raw)
	}

	runnerPin := envOr("QITS_SYSTEM_TARGETS_RUNNER_PIN", PinnedSystemRunnerVersion)
	wsVersion := envOr("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE_VERSION", "")
	mirrorVer := envOr("QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE_VERSION", PinnedMirrorNodeImageVersion)

	workspaceImage := envOr("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE", WorkspaceImagePackage)
	probeFallback := ""
	if runnerRegistry != "" && wsVersion != "" {
		probeFallback = fmt.Sprintf("%s/%s:%s", strings.TrimRight(runnerRegistry, "/"), strings.Trim(workspaceImage, "/"), wsVersion)
	}

	var goPrefix *string
	if v, ok := os.LookupEnv("QITS_GO_MODULE_PREFIX"); ok {
		v = strings.TrimSpace(v)
		goPrefix = &v
	}

	return Config{
		AppName:                appName,
		Environment:            env,
		Domain:                 domain,
		GoPrefix:               goPrefix,
		HTTPPort:               envInt("QITS_HTTP_PORT", 8080),
		HTTPSPort:              envInt("QITS_HTTPS_PORT", 443),
		DatabaseURL:            strings.TrimSpace(os.Getenv("QITS_RESOURCE_POSTGRESQL_DB_URL")),
		EventstreamDatabaseURL: strings.TrimSpace(os.Getenv("QITS_RESOURCE_POSTGRESQL_EVENTSTREAM_URL")),
		EventsURL:              eventsURL,
		EventstreamEnabled:     envBool("QITS_EVENTSTREAM_ENABLED", true),
		IdpURL:                 idpURL,
		IdpClientID:            strings.TrimSpace(os.Getenv("QITS_RESOURCE_IDP_CLIENT_ID")),
		IdpClientSecret:        strings.TrimSpace(os.Getenv("QITS_RESOURCE_IDP_CLIENT_SECRET")),
		AuthRequired:           envBool("QITS_AUTH_MACHINE_REQUIRED", true),
		CertificatesURL:        certsURL,
		IngressAuth:            envBool("QITS_INGRESS_AUTH_ENABLED", true),
		IngressCORS:            envBool("QITS_INGRESS_CORS_ENABLED", true),
		ShutdownDelay:          envDuration("QITS_SHUTDOWN_DELAY", 0),
		TelemetryEnabled:       envBool("QITS_TELEMETRY_ENABLED", true),
		TelemetryURL:           telemetryURL,

		ContainerMemoryInterval: envDuration("QITS_SYSTEM_CONTAINER_MEMORY_INTERVAL", time.Minute),
		HostCgroup:              envOr("QITS_SYSTEM_HOST_CGROUP", "/qits/host-cgroup"),

		DockerBinary:           envOr("QITS_SYSTEM_DOCKER_BINARY", "docker"),
		DockerTimeout:          envDuration("QITS_SYSTEM_DOCKER_TIMEOUT", 10*time.Second),
		GlancesImageRepo:       glancesRepo,
		GlancesImageTag:        envOr("QITS_SYSTEM_GLANCES_IMAGE_TAG", "4.5.6-full"),
		TerminalOwner:          envOr("QITS_SYSTEM_TERMINALS_OWNER", appName),
		TerminalOriginDomain:   originDomain,
		TerminalMaxSessions:    envInt("QITS_SYSTEM_TERMINALS_MAX_SESSIONS", 4),
		TerminalIdleTimeout:    envDuration("QITS_SYSTEM_TERMINALS_IDLE_TIMEOUT", 15*time.Minute),
		TerminalLingerTimeout:  envDuration("QITS_SYSTEM_TERMINALS_LINGER_TIMEOUT", 30*time.Second),
		TerminalReplayBytes:    envInt("QITS_SYSTEM_TERMINALS_REPLAY_BYTES", 65536),
		TerminalWriteQueueSize: envInt("QITS_SYSTEM_TERMINALS_WRITE_QUEUE_SIZE", 64),
		TerminalCloseTimeout:   envDuration("QITS_SYSTEM_TERMINALS_CLOSE_TIMEOUT", 5*time.Second),

		Targets: TargetsConfig{
			RunnerPin:               runnerPin,
			RunnerRegistry:          runnerRegistry,
			RunnerImage:             envOr("QITS_SYSTEM_TARGETS_RUNNER_IMAGE", PinnedSystemRunnerImage),
			ReconnectGrace:          envDuration("QITS_SYSTEM_TARGETS_RECONNECT_GRACE", 60*time.Second),
			HealthInterval:          envDuration("QITS_SYSTEM_TARGETS_HEALTH_INTERVAL", 5*time.Minute),
			HealthTimeout:           envDuration("QITS_SYSTEM_TARGETS_HEALTH_TIMEOUT", 45*time.Second),
			HealthStartupDelay:      envDuration("QITS_SYSTEM_TARGETS_HEALTH_STARTUP_DELAY", 15*time.Second),
			EstateInterval:          envDuration("QITS_SYSTEM_TARGETS_ESTATE_INTERVAL", 30*time.Second),
			DockerTimeout:           envDuration("QITS_SYSTEM_TARGETS_DOCKER_TIMEOUT", 15*time.Second),
			ExecTimeout:             envDuration("QITS_SYSTEM_TARGETS_EXEC_TIMEOUT", 60*time.Second),
			ExecStartTimeout:        envDuration("QITS_SYSTEM_TARGETS_EXEC_START_TIMEOUT", 15*time.Second),
			SignInTimeout:           envDuration("QITS_SYSTEM_TARGETS_SIGN_IN_TIMEOUT", 10*time.Minute+30*time.Second), // the runners' 10 minutes and a margin: their EXPIRED comes first
			CommissionInterval:      envDuration("QITS_SYSTEM_TARGETS_COMMISSION_INTERVAL", 10*time.Minute),
			HeartbeatInterval:       envDuration("QITS_SYSTEM_TARGETS_HEARTBEAT_INTERVAL", 20*time.Second),
			HeartbeatStaleAfter:     envDuration("QITS_SYSTEM_TARGETS_HEARTBEAT_STALE_AFTER", 60*time.Second),
			DrainGrace:              envDuration("QITS_SYSTEM_TARGETS_DRAIN_GRACE", 30*time.Second),
			UsagePublishInterval:    envDuration("QITS_SYSTEM_TARGETS_USAGE_PUBLISH_INTERVAL", 5*time.Second),
			UsageHeartbeatInterval:  envDuration("QITS_SYSTEM_TARGETS_USAGE_HEARTBEAT_INTERVAL", 5*time.Minute),
			EndingNudgeAfter:        envDuration("QITS_SYSTEM_LEASES_ENDING_NUDGE_AFTER", 2*time.Minute),
			EndingDeadline:          envDuration("QITS_SYSTEM_LEASES_ENDING_DEADLINE", 5*time.Minute),
			EndingCheckInterval:     envDuration("QITS_SYSTEM_LEASES_ENDING_CHECK_INTERVAL", 30*time.Second),
			AbsentDeadline:          envDuration("QITS_SYSTEM_LEASES_ABSENT_DEADLINE", 5*time.Minute),
			GrantedDeadline:         envDuration("QITS_SYSTEM_LEASES_GRANTED_DEADLINE", 10*time.Minute),
			AdhocReportGrace:        envDuration("QITS_SYSTEM_LEASES_ADHOC_REPORT_GRACE", 10*time.Minute),
			LeaseRetention:          envDuration("QITS_SYSTEM_LEASES_RETENTION", 30*24*time.Hour),
			AgentLeaseRetention:     envDuration("QITS_SYSTEM_LEASES_AGENT_RETENTION", 7*24*time.Hour),
			LeaseRetentionInterval:  envDuration("QITS_SYSTEM_LEASES_RETENTION_INTERVAL", 1*time.Hour),
			LeaseRetentionBatch:     envInt("QITS_SYSTEM_LEASES_RETENTION_BATCH", 1000),
			LeaseExecRetention:      envDuration("QITS_SYSTEM_LEASE_EXECS_RETENTION", 7*24*time.Hour),
			LeaseExecKeepPerLease:   envInt("QITS_SYSTEM_LEASE_EXECS_KEEP_PER_LEASE", 20),
			LeaseExecRetentionInt:   envDuration("QITS_SYSTEM_LEASE_EXECS_RETENTION_INTERVAL", 1*time.Hour),
			LeaseExecBatch:          envInt("QITS_SYSTEM_LEASE_EXECS_BATCH", 1000),
			OfflineGrace:            envDuration("QITS_SYSTEM_TARGETS_OFFLINE_GRACE", 5*time.Minute),
			OfflineInterval:         envDuration("QITS_SYSTEM_TARGETS_OFFLINE_INTERVAL", 30*time.Second),
			MaintenanceInterval:     envDuration("QITS_SYSTEM_TARGETS_MAINTENANCE_CHECK_INTERVAL", 30*time.Second),
			NodeMemoryReserve:       envOr("QITS_SYSTEM_TARGETS_NODE_MEMORY_RESERVE", "2g"),
			ReleaseIdleMemory:       envOr("QITS_SYSTEM_TARGETS_RELEASE_IDLE_MEMORY", "128m"),
			ReleaseCheckoutMemory:   envOr("QITS_SYSTEM_TARGETS_RELEASE_CHECKOUT_MEMORY", "512m"),
			ReleaseImageBuildMemory: envInt("QITS_SYSTEM_TARGETS_RELEASE_IMAGE_BUILD_MEMORY", 4000),
			ReleaseProvisionGrace:   envDuration("QITS_SYSTEM_TARGETS_RELEASE_PROVISION_GRACE", 10*time.Minute),
			ReleaseKeepGrace:        envDuration("QITS_SYSTEM_TARGETS_RELEASE_KEEP_GRACE", 3*time.Minute),
			ReleaseEstimateRequests: envInt("QITS_SYSTEM_TARGETS_RELEASE_ESTIMATE_REQUESTS", 20),
			ReleaseEstimatePct:      envInt("QITS_SYSTEM_TARGETS_RELEASE_ESTIMATE_PERCENTILE", 75),
			ReleaseCoresPerBuild:    envInt("QITS_SYSTEM_TARGETS_RELEASE_CORES_PER_BUILD", 4),
			ReleasePreparerInterval: envDuration("QITS_SYSTEM_TARGETS_RELEASE_PREPARER_INTERVAL", 30*time.Second),
			MirrorNodeImage:         envOr("QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE", PinnedMirrorNodeImage),
			MirrorNodeImageVersion:  mirrorVer,
			SlotImages:              slotImages,
			WorkspaceImage:          workspaceImage,
			WorkspaceImageVersion:   wsVersion,
			// The package each warm slot image is released as, and the slots it warms (qits-4286,
			// qits-4309). qits/workspace, built by qits-workspace-godaemon, is the one image a
			// WORKSPACE lease runs, a reserved one of a project's own agents too. The Go
			// port named "qits/qits-workspace", which nothing releases, so warm_image stood still
			// from the cutover (2026-12-17) until qits-4286.
			WarmImagePackages: map[string][]string{
				WorkspaceImagePackage: {"WORKSPACE"},
			},
			ProbeImageFallback:       probeFallback,
			ProjectsURL:              projectsURL,
			EgressURL:                egressURL,
			OnboardingURL:            onboardingURL,
			OnboardingPublicBase:     onboardingPublicBase,
			ArtifactsURL:             artifactsURL,
			WorkspacesURL:            workspacesURL,
			LoginIssuesEnabled:       envBool("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_ENABLED", true),
			LoginIssuesConfirm:       envDuration("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_CONFIRM", 5*time.Minute),
			LoginIssuesRecheck:       envDuration("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_RECHECK", 15*time.Minute),
			LoginIssuesProjectSlug:   envOr("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_PROJECT", "qits"),
			LoginIssuesInterval:      envDuration("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_INTERVAL", 60*time.Second),
			LoginIssuesExpiryWarning: envDuration("QITS_SYSTEM_TARGETS_LOGIN_ISSUES_EXPIRY_WARNING", 72*time.Hour),
		},
	}
}

// goPrefixRule is a prefix QITS_GO_MODULE_PREFIX takes, the rule of qits-artifacts and
// qits-release: qits.<a domain of two labels or more>, as every source names its modules.
var goPrefixRule = regexp.MustCompile(`^qits(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?){2,}$`)

// ValidateGoModulePrefix refuses a QITS_GO_MODULE_PREFIX that is no such prefix. Set but blank is
// refused too: it is a value that went missing.
func (c Config) ValidateGoModulePrefix() error {
	if c.GoPrefix != nil && !goPrefixRule.MatchString(*c.GoPrefix) {
		return fmt.Errorf("QITS_GO_MODULE_PREFIX %q is not a module prefix such as qits.example.org", *c.GoPrefix)
	}
	return nil
}

// GoModulePrefix is the prefix of the platform's own Go modules: QITS_GO_MODULE_PREFIX, else
// qits.<QITS_DOMAIN>. Empty without either.
func (c Config) GoModulePrefix() string {
	if c.GoPrefix != nil {
		return *c.GoPrefix
	}
	if d := strings.TrimSpace(c.Domain); d != "" {
		return "qits." + d
	}
	return ""
}

// ValidateSlotImages refuses a configured slot image name no release produces (qits-4309):
// QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE must be a released package, and every
// QITS_SYSTEM_TARGETS_SLOT_IMAGES entry a prefix of one (the default "qits/" is). A registry host
// in front of a name is ignored. The error names the bad value.
func (c Config) ValidateSlotImages() error {
	if repo := slotImageRepository(c.Targets.WorkspaceImage); !releasedSlotImage(repo) {
		return fmt.Errorf("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE names %q, which no release produces (released slot images: %s)",
			c.Targets.WorkspaceImage, releasedSlotImageList())
	}
	for _, prefix := range c.Targets.SlotImages {
		if repo := slotImageRepository(prefix); !releasedSlotImagePrefix(repo) {
			return fmt.Errorf("QITS_SYSTEM_TARGETS_SLOT_IMAGES names %q, which is no prefix of an image a release produces (released slot images: %s)",
				prefix, releasedSlotImageList())
		}
	}
	return nil
}

// slotImageRepository strips a leading registry host (a first segment with '.' or ':', or
// localhost) and surrounding slashes from name.
func slotImageRepository(name string) string {
	repo := strings.TrimSpace(name)
	if slash := strings.IndexByte(repo, '/'); slash > 0 {
		first := repo[:slash]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			repo = repo[slash+1:]
		}
	}
	return strings.Trim(repo, "/")
}

// releasedSlotImage answers whether repo is a released slot image package: one named, or one
// below a released directory.
func releasedSlotImage(repo string) bool {
	if _, ok := ReleasedSlotImages[repo]; ok {
		return true
	}
	for dir := range ReleasedSlotImageDirectories {
		if strings.HasPrefix(repo, dir+"/") && len(repo) > len(dir)+1 {
			return true
		}
	}
	return false
}

// releasedSlotImagePrefix answers whether prefix leads to a released slot image: it is a
// leading part of a released package or directory, or it names a package itself released.
func releasedSlotImagePrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	if releasedSlotImage(prefix) {
		return true
	}
	for pkg := range ReleasedSlotImages {
		if strings.HasPrefix(pkg, prefix) {
			return true
		}
	}
	for dir := range ReleasedSlotImageDirectories {
		if strings.HasPrefix(dir, prefix) {
			return true
		}
	}
	return false
}

func releasedSlotImageList() string {
	names := make([]string, 0, len(ReleasedSlotImages)+len(ReleasedSlotImageDirectories))
	for pkg := range ReleasedSlotImages {
		names = append(names, pkg)
	}
	for dir := range ReleasedSlotImageDirectories {
		names = append(names, dir+"/...")
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// GlancesImage returns the full glances image reference.
func (c Config) GlancesImage() string {
	return c.GlancesImageRepo + ":" + c.GlancesImageTag
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		return fallback
	}
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	// Support simple ISO-8601 durations like PT30S, PT5M, P30D.
	if d, ok := parseISO8601Duration(v); ok {
		return d
	}
	return fallback
}

func parseISO8601Duration(s string) (time.Duration, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !strings.HasPrefix(s, "P") {
		return 0, false
	}
	rest := s[1:]
	var total time.Duration
	inTime := false
	num := 0
	hasDigit := false
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		if ch == 'T' {
			inTime = true
			continue
		}
		if ch >= '0' && ch <= '9' {
			num = num*10 + int(ch-'0')
			hasDigit = true
			continue
		}
		if !hasDigit {
			return 0, false
		}
		switch ch {
		case 'D':
			if inTime {
				return 0, false
			}
			total += time.Duration(num) * 24 * time.Hour
		case 'H':
			if !inTime {
				return 0, false
			}
			total += time.Duration(num) * time.Hour
		case 'M':
			if !inTime {
				return 0, false
			}
			total += time.Duration(num) * time.Minute
		case 'S':
			if !inTime {
				return 0, false
			}
			total += time.Duration(num) * time.Second
		default:
			return 0, false
		}
		num = 0
		hasDigit = false
	}
	if hasDigit {
		return 0, false
	}
	return total, true
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
