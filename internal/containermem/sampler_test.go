package containermem

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const (
	javaID  = "1111111111111111111111111111111111111111111111111111111111111111"
	goID    = "2222222222222222222222222222222222222222222222222222222222222222"
	deadID  = "3333333333333333333333333333333333333333333333333333333333333333"
	oldID   = "4444444444444444444444444444444444444444444444444444444444444444"
	strayID = "5555555555555555555555555555555555555555555555555555555555555555"
)

var now = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

type fakeDocker struct {
	listed    []string
	inspected []inspected
	calls     []string
	failBulk  bool
}

func (f *fakeDocker) Binary() string { return "docker" }

func (f *fakeDocker) Run(_ context.Context, argv []string) (string, error) {
	f.calls = append(f.calls, strings.Join(argv[1:3], " "))
	switch argv[1] {
	case "info":
		return "systemd\n", nil
	case "ps":
		return strings.Join(f.listed, "\n") + "\n", nil
	case "inspect":
		ids := argv[4:]
		if f.failBulk && len(ids) > 1 {
			return "", errors.New("Error: No such object")
		}
		var out []inspected
		for _, id := range ids {
			for _, c := range f.inspected {
				if c.ID == id {
					out = append(out, c)
				}
			}
		}
		if len(out) == 0 {
			return "", errors.New("Error: No such object")
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}
	return "", errors.New("unexpected " + argv[1])
}

type fakeExporter struct{ got []*metricdata.ResourceMetrics }

func (f *fakeExporter) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	f.got = append(f.got, rm)
	return nil
}

func svc(id, app, env, image string, running, oom bool, finished time.Time) inspected {
	var c inspected
	c.ID, c.Name = id, "/"+app+".1.task"
	c.Config.Image = image
	c.Config.Labels = map[string]string{AppNameLabel: app}
	if env != "" {
		c.Config.Env = []string{"PATH=/bin", "QITS_RESOURCE_DB_PASSWORD=secret", env}
	}
	c.State.Running, c.State.OOMKilled = running, oom
	c.State.StartedAt = now.Add(-time.Hour).Format(time.RFC3339Nano)
	if !finished.IsZero() {
		c.State.FinishedAt = finished.Format(time.RFC3339Nano)
	} else {
		c.State.FinishedAt = "0001-01-01T00:00:00Z"
	}
	return c
}

func cgroup(t *testing.T, root, id string, files map[string]string) {
	t.Helper()
	tree(t, root)
	dir := filepath.Join(root, "system.slice", "docker-"+id+".scope")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// tree makes root a cgroup v2 root.
func tree(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func attrs(rm *metricdata.ResourceMetrics) map[string]string {
	out := map[string]string{}
	for _, kv := range rm.Resource.Attributes() {
		out[string(kv.Key)] = kv.Value.AsString()
	}
	return out
}

func gauge(t *testing.T, rm *metricdata.ResourceMetrics, name string) (int64, bool) {
	t.Helper()
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == name {
			return m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value, true
		}
	}
	return 0, false
}

func events(rm *metricdata.ResourceMetrics) map[string]int64 {
	out := map[string]int64{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name != "container.memory.events" {
			continue
		}
		sum := m.Data.(metricdata.Sum[int64])
		for _, dp := range sum.DataPoints {
			v, _ := dp.Attributes.Value(attribute.Key("event"))
			out[v.AsString()] = dp.Value
		}
	}
	return out
}

func byService(f *fakeExporter) map[string]*metricdata.ResourceMetrics {
	out := map[string]*metricdata.ResourceMetrics{}
	for _, rm := range f.got {
		out[attrs(rm)["service.name"]] = rm
	}
	return out
}

func TestTickExportsEveryServiceContainerUnderItsOwnName(t *testing.T) {
	root := t.TempDir()
	full := map[string]string{
		"memory.current": "104857600\n",
		"memory.peak":    "209715200\n",
		"memory.max":     "268435456\n",
		"memory.stat":    "anon 90000000\nfile 10000000\n",
		"memory.events":  "low 0\nhigh 0\nmax 12\noom 1\noom_kill 0\n",
	}
	cgroup(t, root, javaID, full)
	cgroup(t, root, goID, map[string]string{"memory.current": "5", "memory.peak": "7", "memory.max": "max\n"})

	docker := &fakeDocker{
		listed: []string{javaID, goID, oldID},
		inspected: []inspected{
			svc(javaID, "qits-agents", "OTEL_RESOURCE_ATTRIBUTES=service.version=2026.1219.1,deployment.environment.name=dev,service.instance.id=dev-qits-agents",
				"registry.qits.example/qits/qits-agents:2026.1219.1@sha256:abc", true, false, time.Time{}),
			svc(goID, "qits-githost-goservice", "", "registry.qits.example:5000/qits/qits-githost-goservice:2026.1219.2", true, false, time.Time{}),
			// Exited two days ago: left alone.
			svc(oldID, "qits-old", "", "qits/old:1", false, true, now.Add(-48*time.Hour)),
		},
	}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now }}
	n, err := s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("exported %d containers, want 2", n)
	}
	got := byService(exp)

	java := got["qits-agents"]
	if java == nil {
		t.Fatal("qits-agents was not exported")
	}
	a := attrs(java)
	want := map[string]string{
		"service.name": "qits-agents", "service.version": "2026.1219.1", "deployment.environment.name": "dev",
		"service.instance.id": "dev-qits-agents", "container.id": javaID, "container.name": "qits-agents.1.task",
	}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("%s = %q, want %q", k, a[k], v)
		}
	}
	for name, v := range map[string]int64{
		"container.memory.usage": 104857600, "container.memory.peak": 209715200, "container.memory.limit": 268435456,
		"container.memory.anon": 90000000, "container.memory.file": 10000000,
	} {
		if got, ok := gauge(t, java, name); !ok || got != v {
			t.Errorf("%s = %d (%v), want %d", name, got, ok, v)
		}
	}
	if ev := events(java); ev["max"] != 12 || ev["oom"] != 1 || ev["oom_kill"] != 0 || len(ev) != 3 {
		t.Errorf("events = %v", ev)
	}

	goSvc := got["qits-githost-goservice"]
	if goSvc == nil {
		t.Fatal("qits-githost-goservice was not exported")
	}
	if v := attrs(goSvc)["service.version"]; v != "2026.1219.2" {
		t.Errorf("version from the image tag = %q", v)
	}
	if _, ok := gauge(t, goSvc, "container.memory.limit"); ok {
		t.Error("an unlimited container reported a limit")
	}
	if docker.calls[0] != "info --format" {
		t.Errorf("the cgroup driver was not asked first: %v", docker.calls)
	}
}

// An OOM-killed container's cgroup is gone by the next look: its last sample
// is exported with oom_kill at least 1.
func TestTickReportsTheKillOfAContainerThatDied(t *testing.T) {
	root := t.TempDir()
	cgroup(t, root, deadID, map[string]string{"memory.current": "250", "memory.peak": "256", "memory.max": "256",
		"memory.events": "max 40\noom 2\noom_kill 0\n"})
	running := svc(deadID, "qits-release", "", "qits/qits-release:1", true, false, time.Time{})
	docker := &fakeDocker{listed: []string{deadID}, inspected: []inspected{running}}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now }}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Killed: the cgroup went with it.
	if err := os.RemoveAll(filepath.Join(root, "system.slice")); err != nil {
		t.Fatal(err)
	}
	docker.inspected = []inspected{svc(deadID, "qits-release", "", "qits/qits-release:1", false, true, now.Add(-time.Minute))}
	exp.got = nil
	if n, err := s.Tick(context.Background()); err != nil || n != 1 {
		t.Fatalf("Tick = %d, %v", n, err)
	}
	rm := exp.got[0]
	if peak, _ := gauge(t, rm, "container.memory.peak"); peak != 256 {
		t.Errorf("peak = %d, want the last read 256", peak)
	}
	if ev := events(rm); ev["oom_kill"] != 1 || ev["max"] != 40 {
		t.Errorf("events = %v, want oom_kill 1 and max 40", ev)
	}

	// A container the sampler never saw run, that was not killed, is left alone.
	docker.listed = []string{strayID}
	docker.inspected = []inspected{svc(strayID, "qits-x", "", "qits/x:1", false, false, now.Add(-time.Minute))}
	exp.got = nil
	if n, _ := s.Tick(context.Background()); n != 0 {
		t.Errorf("exported %d, want 0", n)
	}
	if len(s.known) != 1 {
		t.Errorf("the gone container is still known: %v", s.known)
	}
}

func TestInspectLeavesOutAContainerThatWent(t *testing.T) {
	root := t.TempDir()
	cgroup(t, root, javaID, map[string]string{"memory.current": "1", "memory.peak": "2"})
	docker := &fakeDocker{
		listed:    []string{javaID, goID},
		inspected: []inspected{svc(javaID, "qits-agents", "", "qits/a:1", true, false, time.Time{})},
		failBulk:  true,
	}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now }}
	if n, err := s.Tick(context.Background()); err != nil || n != 1 {
		t.Fatalf("Tick = %d, %v", n, err)
	}
}

func TestImageTag(t *testing.T) {
	for in, want := range map[string]string{
		"registry.qits.example/qits/a:2026.1219.1@sha256:abc": "2026.1219.1",
		"registry:5000/qits/a":                                "",
		"a:1":                                                 "1",
		"":                                                    "",
	} {
		if got := imageTag(in); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without the host's tree (the bind never reached the container) the sampler
// asks docker nothing, says so once as one error, and resumes once the tree is
// there.
func TestTickWithoutTheHostTreeSaysSoOnce(t *testing.T) {
	root := t.TempDir()
	docker := &fakeDocker{
		listed:    []string{javaID, goID},
		inspected: []inspected{svc(javaID, "qits-agents", "", "qits/a:1", true, false, time.Time{}), svc(goID, "qits-b", "", "qits/b:1", true, false, time.Time{})},
	}
	exp := &fakeExporter{}
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	s := &Sampler{Docker: docker, Exporter: exp, Root: filepath.Join(root, "absent"), Now: func() time.Time { return now }, Log: log}
	for range 3 {
		if n, err := s.Tick(context.Background()); err != nil || n != 0 {
			t.Fatalf("Tick = %d, %v", n, err)
		}
	}
	if len(docker.calls) != 0 {
		t.Errorf("docker was asked without a tree to read: %v", docker.calls)
	}
	if c := strings.Count(logs.String(), "no host cgroup tree"); c != 1 {
		t.Errorf("said %d times, want once:\n%s", c, logs.String())
	}
	if strings.Contains(logs.String(), "no cgroup found for a service container") {
		t.Errorf("blamed a container:\n%s", logs.String())
	}

	// An empty directory (a bind target with nothing behind it) is no tree either.
	s.Root = root
	if n, _ := s.Tick(context.Background()); n != 0 {
		t.Errorf("exported %d from an empty root", n)
	}

	cgroup(t, root, javaID, map[string]string{"memory.current": "1", "memory.peak": "2"})
	cgroup(t, root, goID, map[string]string{"memory.current": "3", "memory.peak": "4"})
	if n, err := s.Tick(context.Background()); err != nil || n != 2 {
		t.Fatalf("Tick with the tree = %d, %v", n, err)
	}
	if !strings.Contains(logs.String(), "host cgroup tree found") {
		t.Errorf("the recovery was not said:\n%s", logs.String())
	}
}

type failingExporter struct {
	fail int
	got  []*metricdata.ResourceMetrics
}

func (f *failingExporter) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	if f.fail > 0 {
		f.fail--
		return errors.New("observability is down")
	}
	f.got = append(f.got, rm)
	return nil
}

// pointStates is the container.state of every data point of rm, by metric.
func pointStates(rm *metricdata.ResourceMetrics) map[string][]string {
	out := map[string][]string{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		var sets []attribute.Set
		switch d := m.Data.(type) {
		case metricdata.Gauge[int64]:
			for _, dp := range d.DataPoints {
				sets = append(sets, dp.Attributes)
			}
		case metricdata.Sum[int64]:
			for _, dp := range d.DataPoints {
				sets = append(sets, dp.Attributes)
			}
		}
		for _, set := range sets {
			v, _ := set.Value(attribute.Key("container.state"))
			out[m.Name] = append(out[m.Name], v.AsString())
		}
	}
	return out
}

func pointTime(rm *metricdata.ResourceMetrics) time.Time {
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if g, ok := m.Data.(metricdata.Gauge[int64]); ok {
			return g.DataPoints[0].Time
		}
		if s, ok := m.Data.(metricdata.Sum[int64]); ok {
			return s.DataPoints[0].Time
		}
	}
	return time.Time{}
}

// qits-4290 criterion 1: a retired container's final sample is exported a
// bounded number of times, stamped when it finished, in series of its own,
// so the running replacement's points are the service's latest.
func TestARetiredContainerIsExportedABoundedNumberOfTimes(t *testing.T) {
	root := t.TempDir()
	cgroup(t, root, deadID, map[string]string{"memory.current": "252", "memory.peak": "256", "memory.max": "256"})
	clock := now
	docker := &fakeDocker{listed: []string{deadID},
		inspected: []inspected{svc(deadID, "qits-artifacts-goservice", "", "qits/a:1", true, false, time.Time{})}}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return clock }}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	lastRead := clock

	// Retired: the 512 MiB version replaces it.
	finished := clock.Add(30 * time.Second)
	cgroup(t, root, javaID, map[string]string{"memory.current": "35", "memory.peak": "40", "memory.max": "512"})
	docker.listed = []string{deadID, javaID}
	docker.inspected = []inspected{
		svc(deadID, "qits-artifacts-goservice", "", "qits/a:1", false, false, finished),
		svc(javaID, "qits-artifacts-goservice", "", "qits/a:2", true, false, time.Time{}),
	}
	dead := 0
	for i := range 40 {
		clock = clock.Add(time.Minute)
		exp.got = nil
		if _, err := s.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, rm := range exp.got {
			if attrs(rm)["container.id"] != deadID {
				if at := pointTime(rm); !at.Equal(clock) {
					t.Errorf("the running container is stamped %v, want %v", at, clock)
				}
				continue
			}
			dead++
			if i >= exitedExports {
				t.Errorf("look %d still exported the retired container", i+1)
			}
			if at := pointTime(rm); !at.Equal(finished) {
				t.Errorf("the retired container is stamped %v, want when it finished %v (last read %v)", at, finished, lastRead)
			}
			if limit, _ := gauge(t, rm, "container.memory.limit"); limit != 256 {
				t.Errorf("limit = %d, want the last read 256", limit)
			}
		}
	}
	if dead != exitedExports {
		t.Errorf("the retired container was exported %d times, want %d", dead, exitedExports)
	}
}

// qits-4290 criterion 2: an OOM kill just before exit still reaches the daily
// table: the final sample carries oom_kill, its exports are made up when one
// fails, and it is stamped on the day the container died even when the look
// that exports it falls on the next day.
func TestAKillJustBeforeExitReachesTheDayItHappened(t *testing.T) {
	root := t.TempDir()
	late := time.Date(2026, 12, 19, 23, 59, 0, 0, time.UTC)
	clock := late
	cgroup(t, root, deadID, map[string]string{"memory.current": "255", "memory.peak": "256", "memory.max": "256",
		"memory.events": "max 40\noom 2\noom_kill 0\n"})
	docker := &fakeDocker{listed: []string{deadID},
		inspected: []inspected{svc(deadID, "qits-artifacts-goservice", "", "qits/a:1", true, false, time.Time{})}}
	exp := &failingExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return clock }}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Killed at 23:59:40; the cgroup goes with it, observability is down for
	// the next two looks.
	if err := os.RemoveAll(filepath.Join(root, "system.slice")); err != nil {
		t.Fatal(err)
	}
	killed := late.Add(40 * time.Second)
	docker.inspected = []inspected{svc(deadID, "qits-artifacts-goservice", "", "qits/a:1", false, true, killed)}
	exp.got, exp.fail = nil, 2
	for range exitedExports + 5 {
		clock = clock.Add(time.Minute)
		if _, err := s.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(exp.got) != exitedExports {
		t.Fatalf("delivered %d exports of the final sample, want %d despite two failures", len(exp.got), exitedExports)
	}
	for _, rm := range exp.got {
		if ev := events(rm); ev["oom_kill"] != 1 || ev["max"] != 40 {
			t.Errorf("events = %v, want oom_kill 1 and max 40", ev)
		}
		if at := pointTime(rm); !at.Equal(killed) || at.Day() != 19 {
			t.Errorf("stamped %v, want the kill's %v on 2026-12-19", at, killed)
		}
	}

	// A container killed before the sampler first saw it run still reports the kill.
	docker.listed = []string{strayID}
	docker.inspected = []inspected{svc(strayID, "qits-x", "", "qits/x:1", false, true, clock.Add(-2*time.Minute))}
	exp.got = nil
	if n, _ := s.Tick(context.Background()); n != 1 || events(exp.got[0])["oom_kill"] != 1 {
		t.Errorf("an unseen OOM-killed container: exported %d, %v", n, exp.got)
	}
}

// qits-4290 criterion 3: every series says whether its container runs.
func TestEverySeriesCarriesTheContainerState(t *testing.T) {
	root := t.TempDir()
	cgroup(t, root, javaID, map[string]string{"memory.current": "1", "memory.peak": "2", "memory.max": "3",
		"memory.stat": "anon 1\nfile 1\n", "memory.events": "max 0\noom 0\noom_kill 0\n"})
	cgroup(t, root, deadID, map[string]string{"memory.current": "1", "memory.peak": "2", "memory.max": "3",
		"memory.stat": "anon 1\nfile 1\n", "memory.events": "max 0\noom 0\noom_kill 0\n"})
	docker := &fakeDocker{listed: []string{javaID, deadID}, inspected: []inspected{
		svc(javaID, "qits-a", "", "qits/a:2", true, false, time.Time{}),
		svc(deadID, "qits-b", "", "qits/b:1", true, false, time.Time{}),
	}}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now }}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	docker.inspected[1] = svc(deadID, "qits-b", "", "qits/b:1", false, false, now.Add(-time.Second))
	exp.got = nil
	if n, err := s.Tick(context.Background()); err != nil || n != 2 {
		t.Fatalf("Tick = %d, %v", n, err)
	}
	for svcName, want := range map[string]string{"qits-a": StateRunning, "qits-b": StateExited} {
		rm := byService(exp)[svcName]
		if got := attrs(rm)["container.state"]; got != want {
			t.Errorf("%s resource container.state = %q, want %q", svcName, got, want)
		}
		states := pointStates(rm)
		if len(states) != 6 {
			t.Errorf("%s exported %d metrics, want 6: %v", svcName, len(states), states)
		}
		for name, ss := range states {
			for _, st := range ss {
				if st != want {
					t.Errorf("%s %s point container.state = %q, want %q", svcName, name, st, want)
				}
			}
		}
	}
}
