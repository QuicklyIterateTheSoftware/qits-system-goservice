package terminal

import (
	"os"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/reads"
)

func TestProtection(t *testing.T) {
	app := func(name string) reads.Identity {
		return reads.Identity{Labels: map[string]string{labelApplication: name}}
	}
	service := func(name string) reads.Identity {
		return reads.Identity{Labels: map[string]string{labelSwarmService: name}}
	}
	bind := func(source string) reads.Identity {
		id := app("qits-ci")
		id.Mounts = []reads.Mount{{Type: "bind", Source: source}}
		return id
	}
	privileged, hostPids := app("qits-ci"), app("qits-ci")
	privileged.Privileged, hostPids.PidMode = true, "host"
	disguised := app("qits-ci")
	disguised.Labels[labelSwarmService] = "dev-qits-idp-goservice"

	for name, c := range map[string]struct {
		id   reads.Identity
		want string // part of the reason, "" when the container is open to every operator
	}{
		"the idp":                             {app("qits-idp-goservice"), "qits-idp"},
		"the idp under an older name":         {app("qits-idp"), "qits-idp"},
		"the idp of the bootstrap's stack":    {service("qits_dev-qits-idp-goservice"), "qits-idp"},
		"one of the two labels is enough":     {disguised, "qits-idp"},
		"the database server":                 {app("qits-oci-postgresql-private"), "qits-oci-postgresql"},
		"the bootstrap's database server":     {service("qits_dev-qits-oci-postgresql-private"), "qits-oci-postgresql"},
		"the deployer":                        {app("qits-deployments-goservice"), "qits-deployments"},
		"the certificate authority":           {app("qits-certificates-goservice"), "qits-certificates"},
		"the agents' way out":                 {service("dev-qits-egress-goservice"), "qits-egress"},
		"the releases":                        {app("qits-release"), "qits-release"},
		"the maker of admin accounts":         {app("qits-onboarding-goservice"), "qits-onboarding"},
		"the git host":                        {app("qits-githost-goservice"), "qits-githost"},
		"the way into the private network":    {service("dev-qits-gateway-service"), "qits-gateway"},
		"the control of the computers":        {service("dev-nodes-control"), "nodes-control"},
		"the docker socket":                   {bind("/var/run/docker.sock"), "every other container"},
		"the docker socket's directory":       {bind("/run/"), "every other container"},
		"the host's files":                    {bind("/"), "every other container"},
		"the volumes of other containers":     {bind("/var/lib/docker/volumes/x/_data"), "every other container"},
		"a privileged container":              {privileged, "every other container"},
		"the host's processes":                {hostPids, "every other container"},
		"no labels":                           {reads.Identity{}, "do not say"},
		"labels of nobody":                    {reads.Identity{Labels: map[string]string{"qits": "x"}}, "do not say"},
		"another service":                     {app("qits-ci"), ""},
		"the reader of database statistics":   {app("qits-database-service"), ""},
		"a name that only begins the same":    {app("qits-idpx"), ""},
		"a service the deployer did not make": {service("dev-other"), ""},
		"the host's cgroups":                  {bind("/sys/fs/cgroup"), ""},
		"a runner's lease":                    {reads.Identity{Labels: map[string]string{"qits.system.runner": "r"}}, ""},
		"a node's container":                  {reads.Identity{Labels: map[string]string{"qits.nodes.id": "n"}}, ""},
	} {
		got := Launch{Kind: KindExec, Identity: c.id}.Protection()
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := (Launch{Kind: KindGlances}).Protection(); got != "" {
		t.Errorf("glances: %q", got)
	}
}

func TestTheReadmeListsTheProtectedServices(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ProtectedServices {
		if !strings.Contains(string(readme), "- `"+s.Application+"`: "+s.Reason) {
			t.Errorf("README.md does not list `%s`: %s", s.Application, s.Reason)
		}
	}
}
