package terminal

import (
	"path"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/reads"
)

// ProtectedServices are the services whose containers only a person with the admin role gets a
// terminal in (qits-5540). This is the one list; the README repeats it and a test compares them.
//
// Application is matched with the platform's prefixes and suffixes (dev-qits-idp-goservice), so that
// a service keeps its protection when it is renamed to another language or deployed elsewhere.
var ProtectedServices = []struct{ Application, Reason string }{
	{"qits-idp", "the identity provider, with its database password and its invitations"},
	{"qits-oci-postgresql", "the one database server of all services, the identity provider's too"},
	{"qits-deployments", "the deployer, with the admin password of the database server"},
	{"qits-certificates", "the platform's own certificate authority, with its private key"},
	{"qits-egress", "the way out for all agents, with the Claude login that they share"},
	{"qits-release", "the releases, with the key that seals the Android signing key"},
	{"qits-onboarding", "the installation of new computers, whose credential makes an admin account at the identity provider"},
	{"qits-githost", "all source code, with the token that pushes to protected branches"},
	{"qits-gateway", "the way into the private network, with its key"},
	{"nodes-control", "the control of the computers, which starts containers on the platform's own one"},
}

// What the platform says a container is. Swarm sets the first on every task, the deployer the second.
const (
	labelSwarmService = "com.docker.swarm.service.name"
	labelApplication  = "qits.platform.deployments.app-name"
)

// workloadLabels are on the containers that are no swarm service but a runner's or a node's.
var workloadLabels = []string{"qits.system.runner", "qits.nodes.id"}

// Protection says why only a person with the admin role may use this terminal; "" when every operator
// may. It is decided by the container's own labels and mounts, never by its name, and a container that
// they do not identify is protected.
func (l Launch) Protection() string {
	if l.Kind != KindExec {
		return ""
	}
	id := l.Identity
	names := []string{id.Labels[labelApplication], id.Labels[labelSwarmService]}
	for _, s := range ProtectedServices {
		for _, name := range names {
			if isService(name, s.Application) {
				return "it belongs to " + s.Application + ", " + s.Reason
			}
		}
	}
	if reachesHost(id) {
		return "it can reach every other container of its host, the identity provider's too"
	}
	if names[0] != "" || names[1] != "" {
		return ""
	}
	for _, label := range workloadLabels {
		if id.Labels[label] != "" {
			return ""
		}
	}
	return "its labels do not say which service it belongs to"
}

// isService says whether name is application, whatever stands around it: dev-qits-idp-goservice and
// qits_dev-qits-idp are qits-idp, qits-idpx is not.
func isService(name, application string) bool {
	parts := "-" + strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(name)) + "-"
	return strings.Contains(parts, "-"+application+"-")
}

// reachesHost says whether a shell in the container is as good as one in any other container of its
// host: by the docker socket, by the host's processes or files, or as a privileged container.
func reachesHost(id reads.Identity) bool {
	if id.Privileged || id.PidMode == "host" {
		return true
	}
	for _, m := range id.Mounts {
		if m.Type != "bind" {
			continue
		}
		source := path.Clean(m.Source)
		switch source {
		case "/", "/proc", "/run", "/var", "/var/run", "/var/lib":
			return true
		}
		if base := path.Base(source); base == "docker.sock" || base == "containerd.sock" ||
			source == "/var/lib/docker" || strings.HasPrefix(source, "/var/lib/docker/") {
			return true
		}
	}
	return false
}
