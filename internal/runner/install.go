// Package runner implements the target runner WebSocket control plane,
// connection registry (with DB-persisted dropped_at), install script renderer,
// and in-flight RPC coordinators (health, docker, image builds, sign-in).
package runner

import (
	_ "embed"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"qits.wohlben.eu/qits-integrations-golib/downloadkey"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

//go:embed runner-install.sh.tmpl
var installScriptTemplate string

const (
	InstallScriptPath = "/system/api/targets/install.sh"
	hostCgroupBind    = "/sys/fs/cgroup:/qits/host-cgroup:ro"
	kernelLogBlock    = "\n" +
		"  # This kind reads the node's kernel log, where the node has one: docker run --device fails\n" +
		"  # outright on a host without it, and a runner start must not.\n" +
		"  if [ -c /dev/kmsg ]; then\n" +
		"    set -- \"$@\" --device /dev/kmsg:/dev/kmsg:r --cap-add SYSLOG\n" +
		"  fi\n" +
		"  set -- \"$@\" \\\n"
	// kvmBlock is, byte for byte, the KVM_BLOCK of the Java runner toolkit's InstallScript
	// (qits-runner-javalib, qits-2397), which this script was ported from: this service only ever
	// serves the system runner's script, the one kind that uses kvm.
	kvmBlock = "\n" +
		"  # This kind hands /dev/kvm on to its leases, where the node has one: docker run --device\n" +
		"  # fails outright on a host without it, and a runner start must not.\n" +
		"  if [ -c /dev/kvm ]; then\n" +
		"    set -- \"$@\" --device /dev/kvm\n" +
		"  fi\n" +
		"  set -- \"$@\" \\\n"
)

var (
	reURL              = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
	reNetworkAccessURL = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._/-]*)?$`)
	reToken            = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)
	reVersion          = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	reRegistry         = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
	reRunnerID         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// reOnboardingToken is a TARGET onboarding token: the old shape qits_onb_t_<base64url of 32
	// bytes>, or, since qits-5197, qits_onb_t_<download key>~<that secret> (the key is 135
	// characters of base64url and '.', and downloadkey.FromToken checks its shape as well).
	reOnboardingToken = regexp.MustCompile(`^qits_onb_t_(?:[A-Za-z0-9_.-]{135}~)?[A-Za-z0-9_-]{43}$`)
	// reDownloadKey is what the Qits-Key header of the line may carry: nothing a shell would touch.
	reDownloadKey = regexp.MustCompile(`^qk1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
)

// Addresses derives the public URLs advertised to target runners.
type Addresses struct {
	domain        string
	registryHost  string
	serviceBase   string
	networkAccess string
	idpURL        string
	eventsURL     string
	projectsURL   string
	githostURL    string
	artifactsURL  string
	// onboardingPublic is qits-onboarding's public one-line script, the base every install line
	// pipes (qits-4232).
	onboardingPublic string
	// onboardingSet says an operator named that base, which then beats the minted token's.
	onboardingSet bool
	// goModulePrefix is what the platform's own Go modules start with (qits-4823): no address, so
	// it need not be the domain's.
	goModulePrefix string
}

// NewAddresses constructs Addresses from runtime Config.
func NewAddresses(cfg config.Config) *Addresses {
	d := strings.TrimSpace(cfg.Domain)
	a := &Addresses{
		domain:           d,
		registryHost:     strings.TrimSpace(cfg.Targets.RunnerRegistry),
		idpURL:           strings.TrimRight(strings.TrimSpace(cfg.IdpURL), "/"),
		eventsURL:        serviceBase(cfg.EventsURL, "/events"),
		projectsURL:      serviceBase(cfg.Targets.ProjectsURL, "/projects"),
		onboardingPublic: strings.TrimRight(strings.TrimSpace(cfg.Targets.OnboardingPublicBase), "/"),
		goModulePrefix:   cfg.GoModulePrefix(),
	}
	a.onboardingSet = a.onboardingPublic != ""
	if d != "" {
		a.serviceBase = "https://system.qits." + d
		a.networkAccess = "https://network-access.qits." + d + "/network-access"
		// The node mirror's bases, as the Java TargetAddresses gave them (qits-4052):
		// the mirror adds /events/… and /projects/api/… itself, and reads git under /git.
		a.eventsURL = "https://events.qits." + d
		a.projectsURL = "https://projects.qits." + d
		a.githostURL = "https://githost.qits." + d + "/git"
		a.artifactsURL = "https://artifacts.qits." + d
		if a.registryHost == "" {
			a.registryHost = "registry.qits." + d
		}
		if a.onboardingPublic == "" {
			a.onboardingPublic = "https://public.qits." + d + "/onboarding"
		}
	}
	return a
}

// serviceBase strips the service's own path from a service URL, so
// https://events.qits.<d>/events gives https://events.qits.<d>.
func serviceBase(raw, path string) string {
	return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(raw), "/"), path)
}

func (a *Addresses) RequireConfigured() error {
	if a.serviceBase == "" || a.registryHost == "" {
		return syserr.ServiceUnavailable("", "QITS_DOMAIN is not configured, so runner addresses cannot be rendered")
	}
	return nil
}

func (a *Addresses) ServiceBase() string      { return a.serviceBase }
func (a *Addresses) RegistryHost() string     { return a.registryHost }
func (a *Addresses) NetworkAccessURL() string { return a.networkAccess }
func (a *Addresses) TokenURL() string {
	if a.domain != "" {
		return "https://idp.qits." + a.domain + "/idp/token"
	}
	return a.idpURL + "/token"
}
func (a *Addresses) EventsURL() string    { return a.eventsURL }
func (a *Addresses) ProjectsURL() string  { return a.projectsURL }
func (a *Addresses) GithostURL() string   { return a.githostURL }
func (a *Addresses) ArtifactsURL() string { return a.artifactsURL }

// OnboardingPublicBase is qits-onboarding's public base, https://public.qits.<domain>/onboarding
// unless QITS_ONBOARDING_PUBLIC_BASE names another: GET on it answers the one-line script. An
// install line takes the minted token's base instead where it may (onboardingBase).
func (a *Addresses) OnboardingPublicBase() string { return a.onboardingPublic }

// onboardingBase is the base one install line pipes. qits-onboarding knows its public address and
// answers it in the pageUrl of each token, so that wins over our default, but only on one of the
// platform's two public hosts: the line runs as root. pageURL holds the token, so it is never logged.
func (a *Addresses) onboardingBase(targetID, pageURL string) string {
	if a.onboardingSet {
		return a.onboardingPublic
	}
	base := pageURL
	if i := strings.IndexAny(base, "?#"); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, "/")
	if strings.HasPrefix(base, "https://") && reURL.MatchString(base) {
		if u, err := url.Parse(base); err == nil && (u.Hostname() == "public.qits."+a.domain || u.Hostname() == "qits.public."+a.domain) {
			return base
		}
	}
	slog.Warn("the onboarding token's pageUrl is missing or not on this platform's public host, so the install line pipes the default",
		"targetId", targetID, "base", a.onboardingPublic)
	return a.onboardingPublic
}
func (a *Addresses) Domain() string { return a.domain }
func (a *Addresses) MirrorHost() string {
	return a.registryHost
}
func (a *Addresses) MirrorURL() string {
	if h := a.MirrorHost(); h != "" {
		return "https://" + h
	}
	return ""
}
func (a *Addresses) GoModulePrefix() string { return a.goModulePrefix }
func (a *Addresses) RegistryMirrors() map[string]string {
	m := map[string]string{}
	mirror := a.MirrorHost()
	if mirror == "" {
		return m
	}
	m["quay.io"] = mirror + "/quay"
	m["registry.access.redhat.com"] = mirror + "/redhat"
	m["docker.io"] = mirror + "/hub"
	return m
}

// Pins reports the pinned version and full image coordinate of an image the targets run: their
// runner's (NewPins) or their node mirror's (NewMirrorPins).
type Pins struct {
	version      string
	registryHost string
	imageRepo    string
	// repositories are those, without registry, a target's own image may be a tag of.
	repositories []string
	// field is what the API calls a target's own image.
	field string
}

func NewPins(cfg config.Config) *Pins {
	return &Pins{
		version:      strings.TrimSpace(cfg.Targets.RunnerPin),
		registryHost: strings.TrimRight(strings.TrimSpace(cfg.Targets.RunnerRegistry), "/"),
		imageRepo:    strings.TrimLeft(strings.TrimSpace(cfg.Targets.RunnerImage), "/"),
		repositories: runnerRepositories,
		field:        "runnerImage",
	}
}

// The node mirror's image repositories (qits-5049): the Java mirror's and that of its Go port, which
// is published under a name of its own for its staged rollout. No other image is a target's mirror.
const (
	JavaMirrorRepository = "qits/qits-mirror-node"
	GoMirrorRepository   = "qits/qits-mirror-node-go"
)

var mirrorRepositories = []string{JavaMirrorRepository, GoMirrorRepository}

// NewMirrorPins are the node mirror's pins (qits-5049): the service pin is MIRROR_NODE in
// Dockerfile.pins, or QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE for its name and
// QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE_VERSION for its version, on the runner's registry.
func NewMirrorPins(cfg config.Config) *Pins {
	return &Pins{
		version:      strings.TrimSpace(cfg.Targets.MirrorNodeImageVersion),
		registryHost: strings.TrimRight(strings.TrimSpace(cfg.Targets.RunnerRegistry), "/"),
		imageRepo:    strings.TrimLeft(strings.TrimSpace(cfg.Targets.MirrorNodeImage), "/"),
		repositories: mirrorRepositories,
		field:        "nodeMirrorImage",
	}
}

func (p *Pins) Version() string { return p.version }

func (p *Pins) Image() string {
	if p.version == "" {
		return ""
	}
	return p.Repository() + ":" + p.version
}

// Repository is the service pin's repository without a tag, e.g. <registry>/qits/qits-system-runner-go.
func (p *Pins) Repository() string {
	return p.repository(p.imageRepo)
}

// Validate refuses a service pin no release produces (qits-4816): its image must be the Go
// runner's repository (the Java runner's was archived, qits-4294), and an image other than the
// pinned one (QITS_SYSTEM_TARGETS_RUNNER_IMAGE) needs a version of its own, for two repositories
// never share one. It does not ask the
// registry, so a registry outage cannot stop the service.
func (p *Pins) Validate() error {
	if !slices.Contains(runnerRepositories, p.imageRepo) {
		return fmt.Errorf("the runner image %q (QITS_SYSTEM_TARGETS_RUNNER_IMAGE, else SYSTEM_RUNNER in Dockerfile.pins) is not one a release produces (released runner images: %s)",
			p.imageRepo, strings.Join(runnerRepositories, ", "))
	}
	if p.imageRepo != config.PinnedSystemRunnerImage && p.version == config.PinnedSystemRunnerVersion {
		return fmt.Errorf("QITS_SYSTEM_TARGETS_RUNNER_IMAGE names %q, but version %s is pinned for %q: set QITS_SYSTEM_TARGETS_RUNNER_PIN to a version of %q too",
			p.imageRepo, p.version, config.PinnedSystemRunnerImage, p.imageRepo)
	}
	return nil
}

// Pin is the runner version and image one target's runner is held to (qits-4294): the target's own
// runner image when it has one, else the service pin. Every per-target read of the pin goes through
// Pins.ForTarget: the Hello's Upgrade and drain decision, the Ack, the install script and the
// target's view. A target's node mirror has such a pin too (qits-5049), read by the Ack and the view.
type Pin struct {
	Version string
	Image   string
	Source  string
}

// UpgradeFrom answers the version a runner reporting runnerVersion is to upgrade to, or "" when it
// runs this pin already, when nothing is pinned, or when it reported no version.
//
// The Hello carries only the runner's version, not its image repository, so versions alone are
// compared. Every release tags a fresh calver timestamp, so a runner still on a version of the
// archived Java runner (qits-4294) never matches a Go pin and is told to upgrade to it.
func (p Pin) UpgradeFrom(runnerVersion string) string {
	if p.Version == "" || runnerVersion == "" || runnerVersion == p.Version {
		return ""
	}
	return p.Version
}

// ForTarget is the effective pin of a target whose own image is override (nil or blank: it
// has none, and takes the service pin). An override that no longer parses, which the door never
// stores, also falls back to the service pin rather than pinning the target to an unusable image.
func (p *Pins) ForTarget(override *string) Pin {
	if override != nil && strings.TrimSpace(*override) != "" {
		if ver, err := p.ParseImage(*override); err == nil {
			return Pin{Version: ver, Image: strings.TrimSpace(*override), Source: apigen.TargetRunnerPinSourceTarget.String()}
		}
	}
	return Pin{Version: p.version, Image: p.Image(), Source: apigen.TargetRunnerPinSourceService.String()}
}

// GoImageRepository is the Go runner's image repository, qits/qits-system-runner-go, and the only
// runner image a target or the service pin may name. The Go runner was published under a name of
// its own for its staged rollout (qits-4816) and the service pin has named it since qits-4818. The
// Java runner, protocol.ImageRepository, was archived on 2026-12-23 (qits-4294): it gets no new tags
// and is no longer accepted, so the Go runner is the only runner.
const GoImageRepository = "qits/qits-system-runner-go"

// runnerRepositories are the repositories, without registry, a target's runner image may be a tag of.
var runnerRepositories = []string{GoImageRepository}

// keptRepositories are the repositories a version a runner reports may be a tag of, for the
// registry gc (qits-4786): the Go runner's and the archived Java runner's (qits-4294). A runner
// reports no repository, and one not yet upgraded off a Java version still runs that image, so a
// reported version is kept under both until no target runs a Java version.
var keptRepositories = []string{GoImageRepository, protocol.ImageRepository}

// repository is repo on the pin's registry host; the bare repo with no registry host.
func (p *Pins) repository(repo string) string {
	if p.registryHost == "" {
		return repo
	}
	return p.registryHost + "/" + repo
}

// ParseImage checks that ref is an image a target may be pinned to and answers its tag: a tag of one
// of the pins' repositories on the service pin's registry, for a runner
// <registry>/qits/qits-system-runner-go:<tag>, the Go runner's. The archived Java runner's repository is refused like any other (qits-4294). The install
// script renders the target's full image and the runner's self-rollover pulls the same one. A
// digest, another registry or another repository is refused.
func (p *Pins) ParseImage(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	allowed := make([]string, len(p.repositories))
	for i, repo := range p.repositories {
		allowed[i] = p.repository(repo) + ":<tag>"
	}
	want := fmt.Sprintf("A target's %s is %s", p.field, strings.Join(allowed, " or "))
	if ref == "" {
		return "", syserr.BadRequest(want + ", not an empty value")
	}
	if strings.Contains(ref, "@") {
		return "", syserr.BadRequest(fmt.Sprintf("%s, not the digest reference '%s'", want, ref))
	}
	i := strings.LastIndex(ref, ":")
	if i < 0 || i < strings.LastIndex(ref, "/") {
		return "", syserr.BadRequest(fmt.Sprintf("%s, not '%s', which names no tag", want, ref))
	}
	known := false
	for _, repo := range p.repositories {
		if ref[:i] == p.repository(repo) {
			known = true
			break
		}
	}
	if !known {
		return "", syserr.BadRequest(fmt.Sprintf("%s, not '%s'", want, ref))
	}
	tag := ref[i+1:]
	if !reVersion.MatchString(tag) {
		return "", syserr.BadRequest(fmt.Sprintf("%s, not '%s', whose tag is not a version", want, ref))
	}
	return tag, nil
}

// KeptRepositories are the repositories, without registry, the registry gc keeps a reported runner
// version under (keptRepositories): the Go runner's and the archived Java runner's (qits-4786: a
// version a runner reports without its repository may be a tag of either).
func KeptRepositories() []string { return append([]string(nil), keptRepositories...) }

// Coordinates splits an image reference on the service pin's registry into its repository without
// the registry host (qits/qits-system-runner-go) and its tag (qits-4786). A digest, a reference
// without a tag or one on another registry is an error. So is a name with a registry host or an
// empty segment left in it, or a tag that is none: the readers of GET /system/api/pins refuse the
// whole answer for one such pin.
func (p *Pins) Coordinates(ref string) (repository, tag string, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.Contains(ref, "@") {
		return "", "", fmt.Errorf("'%s' is not a tagged image reference", ref)
	}
	i := strings.LastIndex(ref, ":")
	if i < 0 || i < strings.LastIndex(ref, "/") || i == len(ref)-1 {
		return "", "", fmt.Errorf("'%s' names no tag", ref)
	}
	repository, tag = ref[:i], ref[i+1:]
	if p.registryHost != "" {
		rest, ok := strings.CutPrefix(repository, p.registryHost+"/")
		if !ok {
			return "", "", fmt.Errorf("'%s' is not on the registry %s", ref, p.registryHost)
		}
		repository = rest
	}
	segments := strings.Split(repository, "/")
	if len(segments) < 2 || slices.Contains(segments, "") || strings.ContainsAny(repository, ":@") || strings.Contains(segments[0], ".") {
		return "", "", fmt.Errorf("'%s' names no <repo>/<image>", ref)
	}
	if !reVersion.MatchString(tag) {
		return "", "", fmt.Errorf("'%s' has a tag that is not a version", ref)
	}
	return repository, tag, nil
}

// InstallScript renders install.sh and per-target install lines, as the Java runner toolkit's
// InstallScript.java did, which they were ported from.
type InstallScript struct {
	addresses *Addresses
	pins      *Pins
}

func NewInstallScript(addresses *Addresses, pins *Pins) *InstallScript {
	return &InstallScript{addresses: addresses, pins: pins}
}

func (s *InstallScript) RequireRenderable() error {
	if err := s.addresses.RequireConfigured(); err != nil {
		return err
	}
	if public := s.addresses.OnboardingPublicBase(); !reURL.MatchString(public) {
		return syserr.ServiceUnavailable("", fmt.Sprintf("A runner install line cannot carry the onboarding base '%s'", public))
	}
	_, err := s.Script()
	return err
}

// Script renders install.sh with the service pin.
func (s *InstallScript) Script() (string, error) {
	return s.ScriptFor(s.pins.Version())
}

// ScriptFor renders install.sh installing runner version ver of the service pin's repository.
func (s *InstallScript) ScriptFor(ver string) (string, error) {
	if ver == "" {
		return "", syserr.ServiceUnavailable("", "No qits-system-runner version is pinned, so there is no runner image to install")
	}
	return s.render(s.addresses.RegistryHost()+"/"+s.pins.imageRepo+":"+ver, ver)
}

// ScriptForImage renders install.sh installing image, a target's own runner image (qits-4294): a
// tag of the Go runner's repository (Pins.ParseImage), which it must be.
func (s *InstallScript) ScriptForImage(image string) (string, error) {
	ver, err := s.pins.ParseImage(image)
	if err != nil {
		return "", syserr.ServiceUnavailable("", "A runner install script cannot carry the runner image: "+err.Error())
	}
	return s.render(strings.TrimSpace(image), ver)
}

func (s *InstallScript) render(image, ver string) (string, error) {
	if ver == "" {
		return "", syserr.ServiceUnavailable("", "No qits-system-runner version is pinned, so there is no runner image to install")
	}
	reg := s.addresses.RegistryHost()
	if !reRegistry.MatchString(reg) || !strings.HasPrefix(image, reg+"/") {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install script cannot carry the registry host '%s'", reg))
	}
	if !reVersion.MatchString(ver) {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install script cannot carry the runner version '%s'", ver))
	}
	netURL := s.addresses.NetworkAccessURL()
	if netURL != "" && !reNetworkAccessURL.MatchString(netURL) {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install script cannot carry the network-access URL '%s'", netURL))
	}
	tuning := []string{
		protocol.EnvPrefix + "DOCKER_TIMEOUT",
		protocol.EnvPrefix + "PULL_TIMEOUT",
		protocol.EnvPrefix + "ROLLOVER_TIMEOUT",
		protocol.EnvPrefix + "CREDENTIAL_VOLUME",
		protocol.EnvPrefix + "M2_VOLUME",
		protocol.EnvPrefix + "PNPM_VOLUME",
	}
	out := installScriptTemplate
	repls := map[string]string{
		"IMAGE":              image,
		"ENV_PREFIX":         protocol.EnvPrefix,
		"NAME_PREFIX":        protocol.NamePrefix,
		"LABEL_ROOT":         protocol.LabelRoot,
		"STATE_DIR":          protocol.StateDir,
		"PAGE":               "the System UI's Targets page",
		"TUNING":             strings.Join(tuning, " "),
		"NETWORK_ACCESS_URL": netURL,
		"HOST_CGROUP":        "    -v " + hostCgroupBind + " \\\n",
		"KERNEL_LOG":         kernelLogBlock,
		"KVM":                kvmBlock,
	}
	for k, v := range repls {
		marker := "{{" + k + "}}"
		if !strings.Contains(out, marker) {
			return "", syserr.ServiceUnavailable("", "runner-install.sh.tmpl has no "+marker)
		}
		out = strings.ReplaceAll(out, marker, v)
	}
	if strings.Contains(out, "{{") {
		return "", syserr.ServiceUnavailable("", "runner-install.sh.tmpl has a placeholder nothing fills")
	}
	return out, nil
}

// Line is the one line a target's runner is installed with (qits-4232). It needs no tunnel: it pipes
// qits-onboarding's public one-line script into a root shell, which redeems the onboarding token
// for the node's tunnel (qits-node-tunnel redeem), waits for qits-system over it, and then fetches
// and runs this service's install.sh with the runner's four values, which it reads from the same
// environment. A token that carries a download key (qits-5197, qits_onb_t_<key>~<secret>) puts it in the
// Qits-Key header of the curl, which the public entry asks of every request that is not on an open path;
// an old-shape token has none and the line is as it was:
//
//	curl -fsSL [-H 'Qits-Key: <key>'] <onboarding base> | sudo env QITS_ONBOARDING_TOKEN='<t>' \
//	  QITS_SYSTEM_RUNNER_URL='…' QITS_SYSTEM_RUNNER_ID='…' QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='…' QITS_SYSTEM_RUNNER_SLOTS='…' sh
//
// pageURL is the pageUrl the onboarding token was minted with, empty when there is none
// (onboardingBase).
func (s *InstallScript) Line(targetID, registrationToken, onboardingToken, pageURL string, slots int) (string, error) {
	base := strings.TrimRight(s.addresses.ServiceBase(), "/")
	if !reURL.MatchString(base) {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install script cannot carry the service base '%s'", base))
	}
	public := s.addresses.onboardingBase(targetID, pageURL)
	if !reURL.MatchString(public) {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install line cannot carry the onboarding base '%s'", public))
	}
	if err := RequireCarriable(registrationToken); err != nil {
		return "", err
	}
	if !reOnboardingToken.MatchString(onboardingToken) {
		return "", syserr.OnboardingUnavailableError("qits-onboarding answered a token the install line cannot carry verbatim")
	}
	if !reRunnerID.MatchString(targetID) {
		return "", syserr.BadRequest(fmt.Sprintf("A runner install line needs the runner's id, not '%s'", targetID))
	}
	if slots < 1 {
		slots = 1
	}
	header := ""
	if key, ok := downloadkey.FromToken(onboardingToken, "qits_onb_t_"); ok {
		if !reDownloadKey.MatchString(key) {
			return "", syserr.OnboardingUnavailableError("qits-onboarding answered a token whose download key the install line cannot carry verbatim")
		}
		header = "-H 'Qits-Key: " + key + "' "
	} else if strings.Contains(onboardingToken, "~") {
		return "", syserr.OnboardingUnavailableError("qits-onboarding answered a token whose download key is malformed")
	}
	return fmt.Sprintf(
		"curl -fsSL %s%s | sudo env QITS_ONBOARDING_TOKEN='%s' %sURL='%s' %sID='%s' %sREGISTRATION_TOKEN='%s' %sSLOTS='%d' sh",
		header, public,
		onboardingToken,
		protocol.EnvPrefix, base,
		protocol.EnvPrefix, targetID,
		protocol.EnvPrefix, registrationToken,
		protocol.EnvPrefix, slots,
	), nil
}

// RequireCarriable checks that a registration token can be embedded safely in single quotes.
func RequireCarriable(token string) error {
	if len(token) == 0 || len(token) > 1024 || !reToken.MatchString(token) {
		return syserr.BadGateway(syserr.CommissionFailed, "the identity provider answered a registration token the install line cannot carry verbatim")
	}
	return nil
}

// LoginCommand renders the operator shell command to sign in a harness on a target's credential volume.
func LoginCommand(volume, probeImage, harness string) string {
	if strings.TrimSpace(volume) == "" {
		volume = "qits-system-runner-credentials"
	}
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "kimi":
		return fmt.Sprintf("docker run --rm -it -v %s:/home/developer/.claude -v %s-kimi:/home/developer/.kimi %s kimi login", volume, volume, probeImage)
	case "agy":
		return fmt.Sprintf("docker run --rm -it --user 1000 --entrypoint agy -v %s:/claude-home -e HOME=/claude-home -e AGY_CLI_DISABLE_AUTO_UPDATE=true %s --no-server --output-format text -p 'Reply with OK'", volume, probeImage)
	default:
		return fmt.Sprintf("docker run --rm -it -v %s:/home/developer/.claude %s claude", volume, probeImage)
	}
}
