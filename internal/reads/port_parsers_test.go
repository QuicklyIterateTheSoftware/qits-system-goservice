package reads

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// --- fixtures: real docker output captured for qits-system-service (see the Java fixtures README) ---

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func lines(t *testing.T, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(string(fixture(t, name)), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out = append(out, m)
	}
	return out
}

func array(t *testing.T, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal(fixture(t, name), &out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func object(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// written is a text that is handed on as docker wrote it.
func written(raw json.RawMessage) string {
	var p *string
	_ = json.Unmarshal(raw, &p)
	return s(p)
}

func s(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func eq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// noSecret asserts the scrubbed environment value never reaches a parsed record.
func noSecret(t *testing.T, v any) {
	t.Helper()
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "not-a-real-secret") || strings.Contains(fmt.Sprintf("%+v", v), "not-a-real-secret") {
		t.Fatalf("an environment VALUE reached the record: %s", raw)
	}
}

func assertKeysOnly(t *testing.T, keys []string, want ...string) {
	t.Helper()
	for _, k := range keys {
		if strings.Contains(k, "=") {
			t.Fatalf("a key carries its value: %q", k)
		}
	}
	for _, w := range want {
		found := false
		for _, k := range keys {
			found = found || k == w
		}
		if !found {
			t.Fatalf("key %s missing from %v", w, keys)
		}
	}
}

// --- NodeParsersTest ---

func TestReadsAContainerList(t *testing.T) {
	var cs []ContainerSummary
	for _, r := range lines(t, "docker-ps.jsonl") {
		cs = append(cs, containerSummaryFrom(r))
	}
	eq(t, "len", len(cs), 3)
	first := cs[0]
	eq(t, "name", s(first.Name), "dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m")
	eq(t, "state", s(first.State), "running")
	eq(t, "status", s(first.Status), "Up 4 hours (healthy)")
	eq(t, "health", s(first.Health), "healthy")
	eq(t, "networks", s(first.Networks), "qits-net")
	eq(t, "ports", s(first.Ports), "8080/tcp")
}

func TestAContainerListCarriesNoLabelMap(t *testing.T) {
	if !strings.Contains(string(fixture(t, "docker-ps.jsonl")), "maintainer=Red Hat, Inc.") {
		t.Fatal("the fixture no longer shows the comma-in-a-label case")
	}
	if _, ok := reflect.TypeOf(ContainerSummary{}).FieldByName("Labels"); ok {
		t.Fatal("ContainerSummary must not offer a labels map parsed from a lossy column")
	}
}

func TestAVolumeIsUnusedExactlyWhenDockerListsItDangling(t *testing.T) {
	rows := lines(t, "docker-volume-ls.jsonl")
	dangling := map[string]struct{}{
		"7eb7a92a58853d4c11ed30173f5227912a1dd1e6ee69bfe924bc2ba6f6ff31fa": {},
		"a-volume-the-list-does-not-hold":                                  {},
	}
	var vs []VolumeSummary
	for _, r := range rows {
		vs = append(vs, volumeSummaryFrom(r, dangling))
	}
	eq(t, "len", len(vs), 4)
	for i, want := range []bool{false, true, false, false} {
		eq(t, fmt.Sprintf("unused[%d]", i), vs[i].Unused, want)
	}
	if !reflect.DeepEqual(vs[1].Labels, map[string]string{"com.docker.volume.anonymous": ""}) {
		t.Fatalf("labels %v", vs[1].Labels)
	}
	if vs[1].CreatedAt != nil {
		t.Fatal("createdAt is never filled by the list")
	}
	// A row without a name is never unused.
	if volumeSummaryFrom(map[string]any{}, map[string]struct{}{"": {}}).Unused {
		t.Fatal("a nameless volume reported unused")
	}
}

func TestReadsAContainerDocument(t *testing.T) {
	c := containerDetailFrom(array(t, "docker-container-inspect.json")[0])
	eq(t, "name", s(c.Name), "dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m")
	eq(t, "id len", len(s(c.ID)), 64)
	eq(t, "state", s(c.State), "running")
	eq(t, "running", c.Running, true)
	eq(t, "health", s(c.Health), "healthy")
	eq(t, "exit", c.ExitCode, 0)
	eq(t, "restarts", c.RestartCount, 0)
	eq(t, "user", s(c.User), "1001")
	if !reflect.DeepEqual(c.Command, []string{"/work/qits-ci", "-Dquarkus.http.host=0.0.0.0"}) {
		t.Fatalf("command %v", c.Command)
	}
	eq(t, "label", c.Labels["qits.platform.deployments.app-name"], "qits-ci")
	eq(t, "network", c.Networks[0].Name, "qits-net")
}

func TestAContainerDocumentNeverCarriesAnEnvironmentValue(t *testing.T) {
	c := containerDetailFrom(array(t, "docker-container-inspect.json")[0])
	assertKeysOnly(t, c.EnvKeys, "QITS_RESOURCE_DB_PASSWORD", "QUARKUS_OIDC_CLIENT_CREDENTIALS_SECRET")
	noSecret(t, c)
}

func TestContainerDocumentEdgeShapes(t *testing.T) {
	c := containerDetailFrom(object(t, `{
		"Id":"abc","Name":"plain","Image":"sha256:1",
		"State":{"Status":"exited","Running":false,"ExitCode":137},
		"Mounts":[{"Type":"bind","Source":"/host","Destination":"/in","Mode":"ro","RW":false},"junk"],
		"NetworkSettings":{"Networks":{"zeta":{"IPAddress":"10.0.0.2"},"alpha":{"IPAddress":"10.0.0.1"}}},
		"Config":{"Env":["NOEQUALS","A=b=c"],"Labels":{"k":null,"n":3}},
		"HostConfig":{"CapAdd":["NET_ADMIN"],"CapDrop":["ALL",null],"Privileged":true,"ReadonlyRootfs":true,"Memory":1073741824,"PidsLimit":512,"OomScoreAdj":-500,"RestartPolicy":{"Name":"always"}}
	}`))
	eq(t, "name without slash kept", s(c.Name), "plain")
	eq(t, "exit", c.ExitCode, 137)
	eq(t, "command empty", len(c.Command), 0)
	eq(t, "mounts", len(c.Mounts), 1)
	eq(t, "bind source", s(c.Mounts[0].Source), "/host")
	eq(t, "writable", c.Mounts[0].Writable, false)
	eq(t, "networks sorted", c.Networks[0].Name+","+c.Networks[1].Name, "alpha,zeta")
	if !reflect.DeepEqual(c.EnvKeys, []string{"NOEQUALS", "A"}) {
		t.Fatalf("env keys %v", c.EnvKeys)
	}
	if !reflect.DeepEqual(c.Labels, map[string]string{"k": "", "n": "3"}) {
		t.Fatalf("labels %v", c.Labels)
	}
	eq(t, "restart", s(c.RestartPolicy), "always")
	eq(t, "mem", c.MemoryBytes, int64(1073741824))
	eq(t, "pids", c.PidsLimit, int64(512))
	eq(t, "oom", c.OomScoreAdj, -500)
	eq(t, "priv", c.Privileged, true)
	eq(t, "ro", c.ReadOnlyRootfs, true)
	if !reflect.DeepEqual(c.CapAdd, []string{"NET_ADMIN"}) || !reflect.DeepEqual(c.CapDrop, []string{"ALL"}) {
		t.Fatalf("caps %v %v", c.CapAdd, c.CapDrop)
	}
	// Nothing at all: empty slices, not nulls, on the wire.
	empty := containerDetailFrom(map[string]any{})
	raw, _ := json.Marshal(empty)
	for _, k := range []string{`"command":[]`, `"envKeys":[]`, `"mounts":[]`, `"networks":[]`, `"labels":{}`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("empty document lacks %s: %s", k, raw)
		}
	}
}

func TestReadsImagesVolumesAndNetworks(t *testing.T) {
	img := imageSummaryFrom(lines(t, "docker-image-ls.jsonl")[0])
	eq(t, "repo", s(img.Repository), "registry.dev.localhost:8080/qits/qits-ci")
	eq(t, "size", s(img.Size), "325MB")
	eq(t, "sizeBytes", img.SizeBytes, int64(325_000_000))
	eq(t, "containers", s(img.Containers), "3")

	vol := volumeSummaryFrom(lines(t, "docker-volume-ls.jsonl")[0], nil)
	eq(t, "driver", s(vol.Driver), "local")
	if !strings.HasPrefix(s(vol.Mountpoint), "/var/lib/docker/volumes/") {
		t.Fatalf("mountpoint %s", s(vol.Mountpoint))
	}

	var nets []NetworkSummary
	for _, r := range lines(t, "docker-network-ls.jsonl") {
		nets = append(nets, networkSummaryFrom(r))
	}
	bridge := nets[0]
	eq(t, "bridge", s(bridge.Name), "bridge")
	eq(t, "internal", bridge.Internal, false)
	eq(t, "ipv6", bridge.Ipv6, false)
	var platform *NetworkSummary
	for i := range nets {
		if s(nets[i].Name) == "qits-platform" {
			platform = &nets[i]
		}
	}
	if platform == nil {
		t.Fatal("no qits-platform network")
	}
	eq(t, "driver", s(platform.Driver), "overlay")
	eq(t, "scope", s(platform.Scope), "swarm")
	eq(t, "label", platform.Labels["qits.platform.deployments.network"], "platform")

	// The CLI prints booleans as the strings "true"/"false".
	internal := networkSummaryFrom(object(t, `{"Internal":"true","IPv6":"TRUE"}`))
	if !internal.Internal || !internal.Ipv6 {
		t.Fatal("string booleans misread")
	}
}

// --- SwarmParsersTest ---

func TestReadsANodeList(t *testing.T) {
	rows := lines(t, "docker-node-ls.jsonl")
	eq(t, "len", len(rows), 1)
	n := nodeSummaryFrom(rows[0])
	eq(t, "id", s(n.ID), "iwbwrdui2z0n62kqcjfo1erwh")
	eq(t, "hostname", s(n.Hostname), "DESKTOP-3630IEI")
	eq(t, "status", s(n.Status), "Ready")
	eq(t, "availability", s(n.Availability), "Active")
	eq(t, "managerStatus", s(n.ManagerStatus), "Leader")
	eq(t, "role", n.Role, "manager")
	eq(t, "engine", s(n.EngineVersion), "29.7.2")
	eq(t, "self", n.Self, true)
	if n.Address != nil {
		t.Fatal("the list has no address column")
	}
	// No manager status: a worker.
	eq(t, "worker", nodeSummaryFrom(object(t, `{"ManagerStatus":"  "}`)).Role, "worker")
	eq(t, "worker", nodeSummaryFrom(map[string]any{}).Role, "worker")
}

func TestReadsANodeDocument(t *testing.T) {
	n := nodeDetailFrom(array(t, "docker-node-inspect.json")[0], true)
	eq(t, "id", s(n.ID), "iwbwrdui2z0n62kqcjfo1erwh")
	eq(t, "hostname", s(n.Hostname), "DESKTOP-3630IEI")
	eq(t, "role", s(n.Role), "manager")
	eq(t, "availability", s(n.Availability), "Active")
	eq(t, "status", s(n.Status), "Ready")
	eq(t, "address", s(n.Address), "192.168.152.4")
	eq(t, "engine", s(n.EngineVersion), "29.7.2")
	eq(t, "arch", s(n.Architecture), "x86_64")
	eq(t, "os", s(n.Os), "linux")
	eq(t, "cpus", n.Cpus, 24.0)
	if n.MemoryBytes <= 0 {
		t.Fatal("memory")
	}
	eq(t, "managerStatus", s(n.ManagerStatus), "Leader")
	eq(t, "self", n.Self, true)
}

func TestANodeDocumentSpeaksTheListsVocabularyForEveryState(t *testing.T) {
	for _, row := range [][4]string{
		{"ready", "active", "Ready", "Active"},
		{"down", "drain", "Down", "Drain"},
		{"unknown", "pause", "Unknown", "Pause"},
	} {
		n := nodeDetailFrom(object(t, `{"ID":"n1","Spec":{"Role":"worker","Availability":"`+row[1]+`"},"Status":{"State":"`+row[0]+`"}}`), false)
		eq(t, "status", s(n.Status), row[2])
		eq(t, "availability", s(n.Availability), row[3])
		if n.ManagerStatus != nil || n.Self {
			t.Fatalf("worker: %v %v", n.ManagerStatus, n.Self)
		}
	}
	// A follower manager speaks its reachability, capitalised; an empty one says nothing.
	f := nodeDetailFrom(object(t, `{"ManagerStatus":{"Leader":false,"Reachability":"unreachable"},"Status":{"State":""}}`), false)
	eq(t, "follower", s(f.ManagerStatus), "Unreachable")
	if f.Status != nil {
		t.Fatal("an empty state capitalises to nil")
	}
	if nodeDetailFrom(object(t, `{"ManagerStatus":{}}`), false).ManagerStatus != nil {
		t.Fatal("manager without reachability")
	}
}

func TestReadsAServiceList(t *testing.T) {
	var ss []ServiceSummary
	for _, r := range lines(t, "docker-service-ls.jsonl") {
		ss = append(ss, serviceSummaryFrom(r))
	}
	eq(t, "len", len(ss), 3)
	eq(t, "name", s(ss[0].Name), "dev-qits-artifacts")
	eq(t, "mode", s(ss[0].Mode), "replicated")
	eq(t, "replicas", s(ss[0].Replicas), "1/1")
	if !strings.HasPrefix(s(ss[0].Image), "registry.dev.localhost:8080/qits/qits-artifacts:") {
		t.Fatal(s(ss[0].Image))
	}
}

func serviceTasks(t *testing.T) []TaskSummary {
	var ts []TaskSummary
	for _, r := range lines(t, "docker-service-ps.jsonl") {
		ts = append(ts, taskSummaryFrom(r))
	}
	return ts
}

func TestReadsAServiceDocumentAndNeverItsEnvironmentValues(t *testing.T) {
	svc := serviceDetailFrom(array(t, "docker-service-inspect.json")[0], serviceTasks(t))
	eq(t, "name", s(svc.Name), "dev-qits-artifacts")
	eq(t, "mode", svc.Mode, "replicated")
	eq(t, "replicas", svc.Replicas, "1/1")
	eq(t, "order", s(svc.UpdateOrder), "stop-first")
	eq(t, "failure", s(svc.UpdateFailureAction), "rollback")
	eq(t, "restart", s(svc.RestartCondition), "any")
	eq(t, "label", svc.Labels["qits.platform.deployments.app-name"], "qits-artifacts")
	eq(t, "nets", len(svc.Networks), 1)
	eq(t, "addr", s(svc.Networks[0].Address), "10.0.1.110/24")
	want := []ServiceMount{
		{Type: ptr("volume"), Source: ptr("dev-qits-artifacts-store"), Target: ptr("/data")},
		{Type: ptr("bind"), Source: ptr("/etc/qits/edge"), Target: ptr("/etc/qits/edge"), ReadOnly: true},
	}
	if !reflect.DeepEqual(svc.Mounts, want) {
		t.Fatalf("mounts %+v", svc.Mounts)
	}
	assertKeysOnly(t, svc.EnvKeys, "QITS_RESOURCE_DB_PASSWORD")
	noSecret(t, svc)
}

func ptr(v string) *string { return &v }

func TestAServiceThatMountsNothingHasNoMounts(t *testing.T) {
	svc := serviceDetailFrom(object(t, `{"Spec":{"Name":"dev-qits-idle","TaskTemplate":{"ContainerSpec":{}},"Mode":{"Replicated":{"Replicas":0}}}}`), []TaskSummary{})
	eq(t, "mounts", len(svc.Mounts), 0)
	eq(t, "replicas", svc.Replicas, "0/0")
	eq(t, "tasks", len(svc.Tasks), 0)
	if svc.Ports != nil {
		t.Fatal("no published ports")
	}
}

func TestAGlobalServiceCountsItsTasksAndPrintsPublishedPorts(t *testing.T) {
	running := TaskSummary{State: ptr("Running 1 minute ago")}
	failed := TaskSummary{State: ptr("Failed 2 minutes ago")}
	svc := serviceDetailFrom(object(t, `{"Spec":{"Mode":{"Global":{}}},"Endpoint":{"Ports":[
		{"PublishedPort":443,"TargetPort":8443,"Protocol":"tcp"},{"PublishedPort":53,"TargetPort":53,"Protocol":"udp"}]}}`),
		[]TaskSummary{running, failed, running})
	eq(t, "mode", svc.Mode, "global")
	eq(t, "replicas", svc.Replicas, "2/3")
	eq(t, "ports", s(svc.Ports), "*:443->8443/tcp, *:53->53/udp")
}

func TestReadsTheTasksWithTheirUntruncatedErrors(t *testing.T) {
	ts := serviceTasks(t)
	eq(t, "len", len(ts), 5)
	eq(t, "desired", s(ts[0].DesiredState), "Running")
	eq(t, "node", s(ts[0].NodeHostname), "DESKTOP-3630IEI")
	if ts[0].Slot == nil || *ts[0].Slot != 1 {
		t.Fatalf("slot %v", ts[0].Slot)
	}
	eq(t, "desired", s(ts[1].DesiredState), "Shutdown")
	if !strings.HasPrefix(s(ts[1].State), "Failed") || !strings.Contains(s(ts[1].Error), "No such container") {
		t.Fatalf("failed task %+v", ts[1])
	}
	// A name without a numeric suffix has no slot; a nameless task neither.
	if taskSummaryFrom(object(t, `{"Name":"dev-qits-edge.node1"}`)).Slot != nil || taskSummaryFrom(map[string]any{}).Slot != nil {
		t.Fatal("slot from a non-numeric suffix")
	}
}

func TestReadsConfigsAndDecodesTheirData(t *testing.T) {
	var cs []ConfigSummary
	for _, r := range lines(t, "docker-config-rows.jsonl") {
		cs = append(cs, configSummaryFrom(r))
	}
	eq(t, "len", len(cs), 2)
	eq(t, "name", s(cs[0].Name), "qits-edge-vhosts")
	eq(t, "created", written(cs[0].CreatedAt), "2026-08-18T04:31:02.113044212Z")
	eq(t, "updated", written(cs[0].UpdatedAt), "2026-08-18T04:31:02.113044212Z")
	eq(t, "label", cs[0].Labels["qits.platform.deployments.target"], "platform")
	if cs[1].Labels == nil || len(cs[1].Labels) != 0 {
		t.Fatalf("an unlabelled config has no labels, not a null: %v", cs[1].Labels)
	}

	d := configDetailFrom(array(t, "docker-config-inspect.json")[0])
	eq(t, "name", s(d.Name), "qits-edge-vhosts")
	eq(t, "binary", d.Binary, false)
	eq(t, "data", d.Data, "registry.dev.localhost -> qits-artifacts\n")
}

func TestABinaryConfigSaysSoRatherThanReturningMojibake(t *testing.T) {
	for name, data := range map[string]string{"invalid utf8": "//4=", "not base64": "%%%"} {
		d := configDetailFrom(object(t, `{"Spec":{"Name":"x","Data":"`+data+`"}}`))
		if !d.Binary || d.Data != "" {
			t.Errorf("%s: %+v", name, d)
		}
	}
	empty := configDetailFrom(object(t, `{"Spec":{"Name":"x"}}`))
	if empty.Binary || empty.Data != "" {
		t.Fatalf("a config with no data: %+v", empty)
	}
}

func TestReadsSecretsAsMetadataOnly(t *testing.T) {
	rows := lines(t, "docker-secret-rows.jsonl")
	eq(t, "len", len(rows), 1)
	sec := secretSummaryFrom(rows[0], nil)
	eq(t, "name", s(sec.Name), "qits-platform-idp-signing-key")
	eq(t, "driver", s(sec.Driver), "")
	eq(t, "created", written(sec.CreatedAt), "2026-08-18T04:31:09.552009133Z")
	if !reflect.DeepEqual(sec.Labels, map[string]string{"qits.platform.deployments.target": "platform"}) {
		t.Fatalf("labels %v", sec.Labels)
	}
	if _, ok := reflect.TypeOf(SecretSummary{}).FieldByName("Data"); ok {
		t.Fatal("there is no field here for a value to be put in")
	}
	if sec.UsedBy == nil || len(sec.UsedBy) != 0 {
		t.Fatalf("usedBy %v", sec.UsedBy)
	}
}

func TestASecretIsUsedByTheServicesWhoseSpecReferencesIt(t *testing.T) {
	secret := lines(t, "docker-secret-rows.jsonl")[0]
	id, name := secret["ID"].(string), secret["Name"].(string)
	services := []map[string]any{
		object(t, `{"name":"dev-qits-ci","secrets":[{"SecretID":"`+id+`","SecretName":"renamed"}]}`),
		object(t, `{"name":"dev-qits-artifacts","secrets":[{"SecretName":"`+name+`"},{"SecretID":"other","SecretName":"other"}]}`),
		object(t, `{"name":"dev-qits-stale","secrets":[{"SecretID":"an-older-one","SecretName":"`+name+`"}]}`),
		object(t, `{"name":"dev-qits-idle","secrets":null}`),
		object(t, `{"secrets":[{"SecretID":"`+id+`"}]}`),
		object(t, `{"name":"dev-qits-ci","secrets":[{"SecretID":"`+id+`"}]}`),
	}
	got := secretSummaryFrom(secret, services).UsedBy
	if !reflect.DeepEqual(got, []string{"dev-qits-artifacts", "dev-qits-ci"}) {
		t.Fatalf("usedBy %v", got)
	}
	if got := secretSummaryFrom(secret, services[3:4]).UsedBy; len(got) != 0 {
		t.Fatalf("idle: %v", got)
	}
}

func TestTheRowTemplatesNeverAskForDataAndPrintTheParsersKeys(t *testing.T) {
	if strings.Contains(configRow, "Data") || strings.Contains(secretRow, "Data") {
		t.Fatal("a list row asks for .Spec.Data")
	}
	for _, k := range []string{"ID", "Name", "CreatedAt", "UpdatedAt", "Labels"} {
		if !strings.Contains(configRow, `"`+k+`":`) || !strings.Contains(secretRow, `"`+k+`":`) {
			t.Errorf("key %s missing from a row template", k)
		}
	}
	if !strings.Contains(secretRow, `"Driver":`) || !strings.Contains(configRow, "{{json .CreatedAt}}") || !strings.Contains(secretRow, "{{json .Spec.Labels}}") {
		t.Fatal("template drift")
	}
}

// --- host-level documents ---

func TestHostInfoSwarmAndDiskUsageFromCapturedOutput(t *testing.T) {
	var info map[string]any
	if err := json.Unmarshal(fixture(t, "docker-info.json"), &info); err != nil {
		t.Fatal(err)
	}
	h := hostInfoFrom(info)
	eq(t, "hostname", s(h.Hostname), "DESKTOP-3630IEI")
	eq(t, "cpus", h.Cpus, 24)
	if h.MemoryBytes <= 0 || s(h.DockerVersion) == "<nil>" || h.Warnings == nil {
		t.Fatalf("host %+v", h)
	}
	sw := swarmInfoFrom(info)
	eq(t, "state", s(sw.State), "active")
	eq(t, "node", s(sw.NodeID), "iwbwrdui2z0n62kqcjfo1erwh")
	eq(t, "addr", s(sw.NodeAddress), "192.168.152.4")
	eq(t, "control", sw.ControlAvailable, true)
	eq(t, "cluster", s(sw.ClusterID), "lysckrdwpfyqovchlqs02nvs1")
	eq(t, "error", s(sw.Error), "")

	u := diskUsageFrom(lines(t, "docker-system-df.jsonl"))
	eq(t, "images", u.ImagesBytes, int64(308_300_000_000))
	eq(t, "containers", u.ContainersBytes, int64(59_340_000))
	eq(t, "volumes", u.VolumesBytes, int64(33_490_000_000))
	eq(t, "cache", u.BuildCacheBytes, int64(302_500_000_000))
	eq(t, "reclaimable", u.ReclaimableBytes, int64(286_800_000_000+110_600+1_492_000_000+103_500_000_000))
	eq(t, "entries", len(u.Entries), 4)

	none := diskUsageFrom(nil)
	if none.ImagesBytes != 0 || none.Entries == nil {
		t.Fatalf("empty df %+v", none)
	}
	// No swarm block at all: zero values, no panic.
	if sw := swarmInfoFrom(map[string]any{}); sw.State != nil || sw.Nodes != 0 {
		t.Fatalf("%+v", sw)
	}
}

func TestHumanSizeToBytes(t *testing.T) {
	cases := map[string]int64{
		"308.3GB":       308_300_000_000,
		"286.8GB (93%)": 286_800_000_000,
		"110.6kB (0%)":  110_600,
		"59.34MB":       59_340_000,
		"325MB":         325_000_000,
		"1.5TB":         1_500_000_000_000,
		"2PB":           2_000_000_000_000_000,
		"0B":            0,
		"42":            42,
		"7b":            7,
		" 3 GB":         3_000_000_000,
		"5XB":           0,
		"N/A":           0,
		"":              0,
		"   ":           0,
	}
	for in, want := range cases {
		v := in
		if got := HumanSizeToBytes(&v); got != want {
			t.Errorf("HumanSizeToBytes(%q) = %d, want %d", in, got, want)
		}
	}
	if HumanSizeToBytes(nil) != 0 {
		t.Fatal("nil")
	}
}

func TestJSONHelpers(t *testing.T) {
	doc := object(t, `{"s":"x","b":true,"f":2.5,"n":3,"arr":[1],"obj":{"k":"v"},"bs":"TRUE"}`)
	eq(t, "string", s(text(doc, "s")), "x")
	eq(t, "bool as text", s(text(doc, "b")), "true")
	eq(t, "float as text", s(text(doc, "f")), "2.5")
	if text(doc, "arr") != nil || text(doc, "obj") != nil || text(doc, "missing") != nil {
		t.Fatal("non-scalar as text")
	}
	if textAt(doc, "s", "deeper") != nil {
		t.Fatal("walking through a scalar")
	}
	eq(t, "int64 float", int64At(doc, "n"), int64(3))
	eq(t, "int64 native", int64At(map[string]any{"v": int64(9)}, "v"), int64(9))
	eq(t, "int64 int", int64At(map[string]any{"v": 4}, "v"), int64(4))
	eq(t, "int64 string", int64At(doc, "s"), int64(0))
	eq(t, "bool string", boolAt(doc, "bs"), true)
	eq(t, "bool float", boolAt(doc, "f"), false)
	eq(t, "strVal nil", strVal(nil), "")
	if len(strMap(doc, "s")) != 0 || len(strSlice(doc, "s")) != 0 || len(nodeSlice(doc, "s")) != 0 {
		t.Fatal("wrong-typed node read as a collection")
	}
	if got := labelColumn(ptr("a=1,=skip,b=x=y, c =2,noeq")); !reflect.DeepEqual(got, map[string]string{"a": "1", "b": "x=y", "c": "2"}) {
		t.Fatalf("labelColumn %v", got)
	}
	if len(labelColumn(nil)) != 0 || len(labelColumn(ptr("  "))) != 0 {
		t.Fatal("empty label column")
	}
	if capitalise(nil) != nil || capitalise(ptr("")) != nil || s(capitalise(ptr("ready"))) != "Ready" {
		t.Fatal("capitalise")
	}
}
