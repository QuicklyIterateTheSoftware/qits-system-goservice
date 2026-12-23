package reads_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

const (
	localNode   = "iwbwrdui2z0n62kqcjfo1erwh"
	knownID     = "b248472f7a8e00bba8cd036232373baed8856d90eb77b06c53f3eb0b321fdb17"
	knownName   = "dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m"
	scrubbed    = "not-a-real-secret"
	secretEnvKy = "QITS_RESOURCE_DB_PASSWORD"
)

func fake(t *testing.T) (*reads.Reader, *testkit.FakeDocker) {
	t.Helper()
	fd := testkit.NewFakeDocker(t)
	cli := dockercli.New(fd.BinaryPath, 10*time.Second, nil)
	return reads.New(cli, 0, 0), fd
}

// scripted is a docker that runs body as /bin/sh.
func scripted(t *testing.T, body string, maxLogChars int) *reads.Reader {
	t.Helper()
	p := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return reads.New(dockercli.New(p, 5*time.Second, nil), 5000, maxLogChars)
}

func calls(t *testing.T, fd *testkit.FakeDocker) []string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(fd.Dir, "calls.log"))
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func refusal(t *testing.T, err error, status int, code string) *syserr.Error {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) {
		t.Fatalf("want a %d refusal, got %T %v", status, err, err)
	}
	if se.Status != status || se.Code != code {
		t.Fatalf("got %d %q (%s), want %d %q", se.Status, se.Code, se.Message, status, code)
	}
	return se
}

func wire(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func deref(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// HostOverviewIT.anOperatorReadsTheMachine — the first screen.
func TestAnOperatorReadsTheMachineOverview(t *testing.T) {
	r, fd := fake(t)
	ctx := context.Background()
	ov, err := r.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := ov.Host
	if deref(h.Hostname) != "fake-host" || deref(h.DockerVersion) != "29.7.2" || deref(h.Os) != "Fedora Linux 43 (WSL)" ||
		h.Cpus != 24 || h.MemoryBytes != 33529409536 || h.Containers != 26 || h.ContainersRunning != 23 || h.Images != 1244 {
		t.Fatalf("host %+v", h)
	}
	if len(h.Warnings) != 1 || !strings.Contains(h.Warnings[0], "bridge-nf-call-iptables") {
		t.Fatalf("warnings %v", h.Warnings)
	}
	if ov.Usage.ImagesBytes != 308300000000 || ov.Usage.VolumesBytes != 33490000000 || ov.Usage.ReclaimableBytes <= 0 {
		t.Fatalf("usage %+v", ov.Usage)
	}
	if deref(ov.Swarm.State) != "active" || ov.Swarm.Nodes != 1 || ov.Swarm.Managers != 1 {
		t.Fatalf("swarm %+v", ov.Swarm)
	}
	// Exactly two docker calls: `info` and `system df`, nothing cached.
	got := calls(t, fd)
	if len(got) != 2 || !strings.HasPrefix(got[0], "info") || !strings.HasPrefix(got[1], "system df") {
		t.Fatalf("calls %v", got)
	}

	// The single-purpose reads answer the same documents.
	host, err := r.Host(ctx)
	if err != nil || deref(host.Hostname) != "fake-host" {
		t.Fatalf("Host: %+v %v", host, err)
	}
	usage, err := r.Usage(ctx)
	if err != nil || len(usage.Entries) != 4 {
		t.Fatalf("Usage: %+v %v", usage, err)
	}
	sw, err := r.Swarm(ctx)
	if err != nil || deref(sw.NodeID) != localNode {
		t.Fatalf("Swarm: %+v %v", sw, err)
	}
	if id, err := r.LocalNodeID(ctx); err != nil || id != localNode {
		t.Fatalf("LocalNodeID %q %v", id, err)
	}
}

// HostOverviewIT.anOperatorReadsTheMachine — what is on this node.
func TestAnOperatorReadsTheLocalNodesInventory(t *testing.T) {
	r, _ := fake(t)
	ctx := context.Background()

	for _, node := range []string{"local", "LOCAL", localNode} {
		cs, err := r.Containers(ctx, node, true)
		if err != nil || len(cs) != 2 || deref(cs[1].State) != "exited" {
			t.Fatalf("Containers(%s, all): %+v %v", node, cs, err)
		}
	}
	running, err := r.Containers(ctx, "local", false)
	if err != nil || len(running) != 1 || deref(running[0].State) != "running" {
		t.Fatalf("Containers(running) %+v %v", running, err)
	}

	c, err := r.Container(ctx, "local", knownName)
	if err != nil {
		t.Fatal(err)
	}
	if deref(c.ID) != knownID || deref(c.State) != "running" || deref(c.Health) != "healthy" ||
		c.Labels["qits.platform.deployments.app-name"] != "qits-ci" {
		t.Fatalf("container %+v", c)
	}
	doc := wire(t, c)
	if !strings.Contains(doc, secretEnvKy) || strings.Contains(doc, scrubbed) {
		t.Fatalf("environment must be keys only: %s", doc)
	}

	imgs, err := r.Images(ctx, "local")
	if err != nil || len(imgs) != 1 || deref(imgs[0].Size) != "325MB" || imgs[0].SizeBytes != 325000000 {
		t.Fatalf("images %+v %v", imgs, err)
	}
	vols, err := r.Volumes(ctx, "local")
	if err != nil || len(vols) != 3 || vols[0].Unused || !vols[1].Unused || vols[1].Labels["qits.system.runner.work-key"] != "ws-10207" {
		t.Fatalf("volumes %+v %v", vols, err)
	}
	nets, err := r.Networks(ctx, "local")
	if err != nil || len(nets) != 2 || deref(nets[0].Name) != "qits-net" || !nets[1].Internal {
		t.Fatalf("networks %+v %v", nets, err)
	}

	logs, err := r.Logs(ctx, "local", knownName, 100)
	if err != nil || logs.Truncated || !strings.Contains(logs.Text, "the last line of the log") {
		t.Fatalf("logs %+v %v", logs, err)
	}
}

func TestEmptyInventoriesAreEmptyLists(t *testing.T) {
	r, fd := fake(t)
	ctx := context.Background()
	for _, m := range []string{"no-containers", "no-images", "no-volumes", "no-networks", "no-nodes", "no-services", "no-configs", "no-secrets", "no-node-tasks"} {
		if err := fd.SetMarker(m, true); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, n int, err error) {
		t.Helper()
		if err != nil || n != 0 {
			t.Errorf("%s: n=%d err=%v", what, n, err)
		}
	}
	cs, err := r.Containers(ctx, "local", false)
	check("containers", len(cs), err)
	im, err := r.Images(ctx, "local")
	check("images", len(im), err)
	vs, err := r.Volumes(ctx, "local")
	check("volumes", len(vs), err)
	ns, err := r.Networks(ctx, "local")
	check("networks", len(ns), err)
	nodes, err := r.Nodes(ctx)
	check("nodes", len(nodes), err)
	ss, err := r.Services(ctx)
	check("services", len(ss), err)
	cf, err := r.Configs(ctx)
	check("configs", len(cf), err)
	sc, err := r.Secrets(ctx)
	check("secrets", len(sc), err)
	if sc == nil {
		t.Error("secrets must be an empty list, not null")
	}
	ts, err := r.NodeTasks(ctx, localNode)
	check("node tasks", len(ts), err)
}

// TerminalRefusalIT / HostOverviewIT: only the local node is reachable; unknown objects are 404.
func TestRefusals(t *testing.T) {
	r, fd := fake(t)
	ctx := context.Background()

	_, err := r.Containers(ctx, "some-other-node", false)
	refusal(t, err, 409, syserr.NodeRemote)
	_, err = r.Container(ctx, "some-other-node", knownName)
	refusal(t, err, 409, syserr.NodeRemote)
	_, err = r.Logs(ctx, "x", knownName, 10)
	refusal(t, err, 409, syserr.NodeRemote)
	_, err = r.Images(ctx, "x")
	refusal(t, err, 409, syserr.NodeRemote)
	_, err = r.Volumes(ctx, "x")
	refusal(t, err, 409, syserr.NodeRemote)
	_, err = r.Networks(ctx, "x")
	refusal(t, err, 409, syserr.NodeRemote)

	_, err = r.Container(ctx, "local", "no-such-thing")
	refusal(t, err, 404, "")
	_, err = r.Logs(ctx, "local", "no-such-thing", 10)
	refusal(t, err, 404, "")
	_, err = r.Container(ctx, "local", "--format")
	refusal(t, err, 400, "")
	_, err = r.Logs(ctx, "local", "-f", 10)
	refusal(t, err, 400, "")
	_, err = r.Logs(ctx, "local", knownName, 0)
	refusal(t, err, 400, "")

	_, err = r.Node(ctx, "nope")
	refusal(t, err, 404, "")
	_, err = r.Node(ctx, "-x")
	refusal(t, err, 400, "")
	_, err = r.NodeTasks(ctx, "nope")
	refusal(t, err, 404, "")
	_, err = r.NodeTasks(ctx, "a b")
	refusal(t, err, 400, "")
	_, err = r.Service(ctx, "nope")
	refusal(t, err, 404, "")
	_, err = r.Service(ctx, ";rm")
	refusal(t, err, 400, "")
	_, err = r.Config(ctx, "nope")
	refusal(t, err, 404, "")
	_, err = r.Config(ctx, "../etc")
	refusal(t, err, 400, "")

	// A bad reference never reaches docker.
	for _, c := range calls(t, fd) {
		if strings.Contains(c, "--format --") || strings.Contains(c, ";rm") || strings.Contains(c, "../etc") {
			t.Fatalf("an invalid ref reached docker: %q", c)
		}
	}
}

func TestLogsTailIsClampedAndOutputBounded(t *testing.T) {
	r, fd := fake(t)
	if _, err := r.Logs(context.Background(), "local", knownName, 999999); err != nil {
		t.Fatal(err)
	}
	if got := calls(t, fd); !strings.Contains(got[len(got)-1], "logs --tail 5000 -- "+knownName) {
		t.Fatalf("tail not clamped: %v", got)
	}
	small := reads.New(dockercli.New(fd.BinaryPath, 10*time.Second, nil), 10, 12)
	chunk, err := small.Logs(context.Background(), "local", knownName, 3)
	if err != nil || !chunk.Truncated || len(chunk.Text) != 12 || !strings.HasSuffix(chunk.Text, "of the log\n") {
		t.Fatalf("%+v %v", chunk, err)
	}
}

// HostOverviewIT.anOperatorReadsTheSwarm.
func TestAnOperatorReadsTheSwarm(t *testing.T) {
	r, _ := fake(t)
	ctx := context.Background()

	nodes, err := r.Nodes(ctx)
	if err != nil || len(nodes) != 1 || deref(nodes[0].Hostname) != "fake-host" || deref(nodes[0].ManagerStatus) != "Leader" {
		t.Fatalf("nodes %+v %v", nodes, err)
	}
	n, err := r.Node(ctx, localNode)
	if err != nil || deref(n.Role) != "manager" || deref(n.ManagerStatus) != "Leader" || deref(n.Address) != "192.168.152.4" || !n.Self {
		t.Fatalf("node %+v %v", n, err)
	}
	if n.Labels["zone"] != "fsn1" || n.Cpus != 24 {
		t.Fatalf("node %+v", n)
	}
	tasks, err := r.NodeTasks(ctx, localNode)
	if err != nil || len(tasks) != 2 || !strings.Contains(deref(tasks[1].Error), "non-zero exit") {
		t.Fatalf("node tasks %+v %v", tasks, err)
	}

	svcs, err := r.Services(ctx)
	if err != nil || len(svcs) != 2 || deref(svcs[0].Name) != "dev-qits-artifacts" {
		t.Fatalf("services %+v %v", svcs, err)
	}
	svc, err := r.Service(ctx, "dev-qits-artifacts")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Replicas != "1/1" || deref(svc.UpdateOrder) != "stop-first" || len(svc.Tasks) != 2 ||
		!strings.Contains(deref(svc.Tasks[1].Error), "No such container") {
		t.Fatalf("service %+v", svc)
	}
	if doc := wire(t, svc); !strings.Contains(doc, secretEnvKy) || strings.Contains(doc, scrubbed) {
		t.Fatalf("service environment leaked: %s", doc)
	}
	idle, err := r.Service(ctx, "dev-qits-idle")
	if err != nil || idle.Replicas != "0/0" || len(idle.Tasks) != 0 || len(idle.Mounts) != 0 {
		t.Fatalf("idle %+v %v", idle, err)
	}

	cfgs, err := r.Configs(ctx)
	if err != nil || len(cfgs) != 1 || deref(cfgs[0].Name) != "qits-edge-vhosts" || cfgs[0].Labels["qits.platform.deployments.target"] != "platform" {
		t.Fatalf("configs %+v %v", cfgs, err)
	}
	cfg, err := r.Config(ctx, "qits-edge-vhosts")
	if err != nil || !strings.Contains(cfg.Data, "registry.dev.localhost") || cfg.Binary {
		t.Fatalf("config %+v %v", cfg, err)
	}
	bin, err := r.Config(ctx, "qits-binary-config")
	if err != nil || !bin.Binary || bin.Data != "" {
		t.Fatalf("binary config %+v %v", bin, err)
	}
	empty, err := r.Config(ctx, "qits-empty-config")
	if err != nil || empty.Binary || empty.Data != "" || len(empty.Labels) != 0 {
		t.Fatalf("empty config %+v %v", empty, err)
	}

	secrets, err := r.Secrets(ctx)
	if err != nil || len(secrets) != 2 {
		t.Fatalf("secrets %+v %v", secrets, err)
	}
	// Sorted by name; the signing key is used by the service that references it.
	if deref(secrets[0].Name) != "qits-dns-hetzner-token-2d945672e91b" || len(secrets[0].UsedBy) != 0 {
		t.Fatalf("secret[0] %+v", secrets[0])
	}
	if deref(secrets[1].Name) != "qits-platform-idp-signing-key" || len(secrets[1].UsedBy) != 1 || secrets[1].UsedBy[0] != "dev-qits-artifacts" {
		t.Fatalf("secret[1] %+v", secrets[1])
	}
}

// qits-2487: a config/secret removed between `ls` and `inspect` is retried once, not a 503.
func TestListThenInspectRaceIsRetriedOnce(t *testing.T) {
	r, fd := fake(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(fd.Dir, "inspect-race-config"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgs, err := r.Configs(ctx)
	if err != nil || len(cfgs) != 1 {
		t.Fatalf("retry did not recover: %+v %v", cfgs, err)
	}
	// Twice in a row is not a race but an outage.
	if err := os.WriteFile(filepath.Join(fd.Dir, "inspect-race-secret"), []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = r.Secrets(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
}

func TestListFailuresAreUnavailable(t *testing.T) {
	ctx := context.Background()
	down := scripted(t, `echo "Cannot connect to the Docker daemon" >&2; exit 1`, 0)
	_, err := down.Overview(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Host(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Swarm(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Usage(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Containers(ctx, "nodeid", false)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Nodes(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Services(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Configs(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Secrets(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Node(ctx, localNode)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.NodeTasks(ctx, localNode)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Service(ctx, "svc")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.Config(ctx, "cfg")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = down.RequireRunningContainer(ctx, "c")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// Local-node reads whose info works but whose own command fails.
	partial := scripted(t, `case "$1" in info) echo '{"Swarm":{"NodeID":"n1"}}';; *) echo "daemon hiccup" >&2; exit 1;; esac`, 0)
	_, err = partial.Overview(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Container(ctx, "n1", "c")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Logs(ctx, "n1", "c", 5)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Images(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Volumes(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Networks(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Containers(ctx, "n1", true)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = partial.Node(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// Volumes: the dangling list answers but the full list does not.
	vol := scripted(t, `case "$*" in info*) echo '{"Swarm":{"NodeID":"n1"}}';; *dangling*) echo v1;; *) exit 1;; esac`, 0)
	_, err = vol.Volumes(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// Node inspect works, the info behind `self` does not.
	nodeOnly := scripted(t, `case "$1" in node) echo '[{"ID":"n1"}]';; *) exit 1;; esac`, 0)
	_, err = nodeOnly.Node(ctx, "n1")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// Service inspect works, its task list does not.
	svcOnly := scripted(t, `case "$2" in inspect) echo '[{"Spec":{"Name":"s"}}]';; *) exit 1;; esac`, 0)
	_, err = svcOnly.Service(ctx, "s")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// Secrets list fine, service usage list never does.
	sec := scripted(t, `case "$1 $2" in "secret ls") echo s1;; "secret inspect") echo '{"ID":"s1","Name":"x"}';; *) exit 1;; esac`, 0)
	_, err = sec.Secrets(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
}

func TestMalformedDockerOutput(t *testing.T) {
	ctx := context.Background()
	noInfo := scripted(t, `exit 0`, 0)
	se := refusal(t, func() error { _, err := noInfo.Host(ctx); return err }(), 503, syserr.DockerUnavailable)
	if !strings.Contains(se.Message, "no info document") {
		t.Fatal(se.Message)
	}

	garbage := scripted(t, `echo 'not json'`, 0)
	_, err := garbage.Configs(ctx)
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = garbage.Container(ctx, "local", "c")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = garbage.Node(ctx, "n")
	refusal(t, err, 503, syserr.DockerUnavailable)
	_, err = garbage.NodeTasks(ctx, "n")
	refusal(t, err, 503, syserr.DockerUnavailable)

	// An empty inspect array is a 404, not a crash.
	emptyArr := scripted(t, `echo '[]'`, 0)
	_, err = emptyArr.Container(ctx, "local", "c")
	refusal(t, err, 404, "")
	_, err = emptyArr.Config(ctx, "c")
	refusal(t, err, 404, "")

	// "not found" wording also maps to 404 for swarm objects.
	notFound := scripted(t, `echo "Error: service s not found" >&2; exit 1`, 0)
	_, err = notFound.Service(ctx, "s")
	refusal(t, err, 404, "")

	// "No such object" is docker's other container wording.
	noObj := scripted(t, `echo "Error: No such object: c" >&2; exit 1`, 0)
	_, err = noObj.RequireRunningContainer(ctx, "c")
	refusal(t, err, 404, "")

	// An `ls` that lists nothing at all after a failed first try still answers.
	flaky := filepath.Join(t.TempDir(), "count")
	retry := scripted(t, `if [ ! -f `+flaky+` ]; then touch `+flaky+`; exit 1; fi; exit 0`, 0)
	cfgs, err := retry.Configs(ctx)
	if err != nil || len(cfgs) != 0 {
		t.Fatalf("retried ls: %v %v", cfgs, err)
	}
}

func TestRequireLocalWithoutASwarm(t *testing.T) {
	ctx := context.Background()
	r := scripted(t, `echo '{"Name":"h"}'`, 0)
	if id, err := r.LocalNodeID(ctx); err != nil || id != "" {
		t.Fatalf("%q %v", id, err)
	}
	if err := r.RequireLocal(ctx, "local"); err != nil {
		t.Fatal(err)
	}
	// Outside a swarm no node id matches, not even the empty one.
	refusal(t, r.RequireLocal(ctx, ""), 409, syserr.NodeRemote)
}

func TestTheLocalNodeIsNamedByItsHostname(t *testing.T) {
	ctx := context.Background()
	r := scripted(t, `echo '{"Name":"ws-proof","Swarm":{"NodeID":"abc"}}'`, 0)
	for _, node := range []string{"ws-proof", "WS-Proof", "abc", "local"} {
		if err := r.RequireLocal(ctx, node); err != nil {
			t.Errorf("%s: %v", node, err)
		}
	}
	for _, node := range []string{"", "ABC", "workstation"} {
		refusal(t, r.RequireLocal(ctx, node), 409, syserr.NodeRemote)
	}
}

// TerminalRefusalIT: an exec terminal needs a canonical, running container.
func TestRequireRunningContainer(t *testing.T) {
	r, _ := fake(t)
	ctx := context.Background()
	for _, ref := range []string{knownName, "b248472f7a8e", knownID} {
		got, err := r.RequireRunningContainer(ctx, ref)
		if err != nil || got.ID != knownID || got.Name != knownName || !got.Running {
			t.Fatalf("%s: %+v %v", ref, got, err)
		}
	}
	se := refusal(t, func() error { _, err := r.RequireRunningContainer(ctx, "a-stopped-one"); return err }(), 409, "")
	if !strings.Contains(se.Message, "a-stopped-one is not running") {
		t.Fatal(se.Message)
	}
	_, err := r.RequireRunningContainer(ctx, "ghost")
	refusal(t, err, 404, "")
	_, err = r.RequireRunningContainer(ctx, "--privileged")
	refusal(t, err, 400, "")

	short := scripted(t, `echo 'onlyonefield'`, 0)
	_, err = short.RequireRunningContainer(ctx, "c")
	refusal(t, err, 404, "")
	badID := scripted(t, `echo 'NOT-HEX|true|/x'`, 0)
	_, err = badID.RequireRunningContainer(ctx, "c")
	refusal(t, err, 400, "")
}
