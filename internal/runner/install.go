// Package runner implements the target runner WebSocket control plane,
// connection registry (with DB-persisted dropped_at), install script renderer,
// and in-flight RPC coordinators (health, docker, exec, sign-in).
package runner

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"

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
	// kvmBlock is InstallScript.KVM_BLOCK of qits-runner-javalib (qits-2397), byte for byte: this
	// service only ever serves the system runner's script, the one kind that uses kvm.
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
	// reOnboardingToken is a TARGET onboarding token, qits_onb_t_<base64url of 32 bytes>.
	reOnboardingToken = regexp.MustCompile(`^qits_onb_t_[A-Za-z0-9_-]{43}$`)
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
	}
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
// unless QITS_ONBOARDING_PUBLIC_BASE names another: GET on it answers the one-line script.
func (a *Addresses) OnboardingPublicBase() string { return a.onboardingPublic }
func (a *Addresses) Domain() string               { return a.domain }
func (a *Addresses) MirrorHost() string {
	return a.registryHost
}
func (a *Addresses) MirrorURL() string {
	if h := a.MirrorHost(); h != "" {
		return "https://" + h
	}
	return ""
}
func (a *Addresses) GoModulePrefix() string {
	if a.domain == "" {
		return ""
	}
	return "qits." + a.domain
}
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

// Pins reports the pinned runner version and full image coordinate.
type Pins struct {
	version      string
	registryHost string
	imageRepo    string
}

func NewPins(cfg config.Config) *Pins {
	return &Pins{
		version:      strings.TrimSpace(cfg.Targets.RunnerPin),
		registryHost: strings.TrimRight(strings.TrimSpace(cfg.Targets.RunnerRegistry), "/"),
		imageRepo:    strings.TrimLeft(strings.TrimSpace(cfg.Targets.RunnerImage), "/"),
	}
}

func (p *Pins) Version() string { return p.version }

func (p *Pins) Image() string {
	if p.version == "" {
		return ""
	}
	if p.registryHost == "" {
		return p.imageRepo + ":" + p.version
	}
	return p.registryHost + "/" + p.imageRepo + ":" + p.version
}

// InstallScript renders install.sh and per-target install lines matching InstallScript.java.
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

func (s *InstallScript) Script() (string, error) {
	ver := s.pins.Version()
	if ver == "" {
		return "", syserr.ServiceUnavailable("", "No qits-system-runner version is pinned, so there is no runner image to install")
	}
	reg := s.addresses.RegistryHost()
	if !reRegistry.MatchString(reg) {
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
		"IMAGE":              reg + "/" + protocol.ImageRepository + ":" + ver,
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
// environment:
//
//	curl -fsSL https://public.qits.<d>/onboarding | sudo env QITS_ONBOARDING_TOKEN='<t>' \
//	  QITS_SYSTEM_RUNNER_URL='…' QITS_SYSTEM_RUNNER_ID='…' QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='…' QITS_SYSTEM_RUNNER_SLOTS='…' sh
func (s *InstallScript) Line(targetID, registrationToken, onboardingToken string, slots int) (string, error) {
	base := strings.TrimRight(s.addresses.ServiceBase(), "/")
	if !reURL.MatchString(base) {
		return "", syserr.ServiceUnavailable("", fmt.Sprintf("A runner install script cannot carry the service base '%s'", base))
	}
	public := s.addresses.OnboardingPublicBase()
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
	return fmt.Sprintf(
		"curl -fsSL %s | sudo env QITS_ONBOARDING_TOKEN='%s' %sURL='%s' %sID='%s' %sREGISTRATION_TOKEN='%s' %sSLOTS='%d' sh",
		public,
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
	if strings.TrimSpace(probeImage) == "" {
		probeImage = "qits/qits-workspace:latest"
	}
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "kimi":
		return fmt.Sprintf("docker run --rm -it -v %s:/home/developer/.claude -v %s-kimi:/home/developer/.kimi %s kimi login", volume, volume, probeImage)
	default:
		return fmt.Sprintf("docker run --rm -it -v %s:/home/developer/.claude %s claude", volume, probeImage)
	}
}
