// Package containermem reads the memory of every service container on this
// node, in one place, and exports it as each service's own container.memory.*
// series (qits-3830): Java and Go services alike, with the service's name and
// deployed version, so qits-observability can keep the daily peak.
//
// qits-system-go runs on the platform swarm's node with the docker socket and
// the host's cgroup tree (/sys/fs/cgroup bound read-only at
// QITS_SYSTEM_HOST_CGROUP). Every minute the sampler lists the containers
// carrying qits-deployments' label qits.platform.deployments.app-name,
// inspects them, reads each running one's cgroup v2 with
// qits-integrations-golib cgroupmem, and exports one OTLP resource per
// container:
//
//	service.name                 the app-name label (what the service itself exports under)
//	service.version              from the container's OTEL_RESOURCE_ATTRIBUTES, else the image tag
//	deployment.environment.name  from OTEL_RESOURCE_ATTRIBUTES
//	service.instance.id          from OTEL_RESOURCE_ATTRIBUTES
//	container.id, container.name the container
//	container.state              running or exited
//
//	container.memory.usage   memory.current
//	container.memory.peak    memory.peak (high-water mark since the container started)
//	container.memory.limit   memory.max, when it is not "max"
//	container.memory.anon    memory.stat anon
//	container.memory.file    memory.stat file
//	container.memory.events  memory.events max, oom, oom_kill (cumulative, by event)
//
// Every data point also carries container.state (running or exited), so an
// exited container's points form series of their own: observability keys a
// series by its point attributes, not its resource, and the latest point of a
// service's running series is therefore never a retired container's
// (qits-4290).
//
// A container that exited keeps the last sample read while it ran, and its
// oom_kill is at least 1 when docker says it was OOM killed: its cgroup goes
// with its processes, so the kill would otherwise never be read. That final
// sample is exported exitedExports times, so the kill reaches observability's
// daily memory table even across a failed export or an observability restart
// before its minute's flush, and then left alone. It is stamped with the time
// the container finished (or its last reading, when later), never with the
// current time, so it lands on the day the container exited: the table keeps
// each counter's daily max, and a final sample re-stamped onto a later day
// would read as a fresh kill there. A container that finished more than
// exitedFor ago is never exported, whatever is left of its count.
//
// The host's tree must actually be there: Root has to be a cgroup v2 root
// (it holds cgroup.controllers). When it is not, nothing can be located, so
// the sampler says so once, as one error naming the missing bind, and reads
// no container until the tree appears; it does not blame each container in
// turn. A declared bind reaches a swarm service only when the service is
// created: qits-deployments' update keeps a live service's mounts, so a bind
// added to a running service needs that service recreated (qits-3830).
//
// The sampler sees one node. A swarm of several nodes needs one per node.
package containermem

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"qits.wohlben.eu/qits-integrations-golib/cgroupmem"
)

// AppNameLabel is the container label qits-deployments puts on every service
// task: the deployed application's name, which is its service.name.
const AppNameLabel = "qits.platform.deployments.app-name"

// exitedFor is how long after it finished an exited container may still be
// exported (while it has exports left).
const exitedFor = 24 * time.Hour

// exitedExports is how many times an exited container's final sample is
// exported: one minute apart, enough for an export that fails, or an
// observability restart before its once-a-minute flush of the daily table, to
// be made up, few enough that a retired container does not linger.
const exitedExports = 5

// Container states, the container.state attribute.
const (
	StateRunning = "running"
	StateExited  = "exited"
)

const scopeName = "qits-system-go/containermem"

// Docker runs a docker CLI argv and answers its output. dockercli.CLI is one.
type Docker interface {
	Binary() string
	Run(ctx context.Context, argv []string) (string, error)
}

// Exporter sends one resource's metrics. otlpmetrichttp.Exporter is one.
type Exporter interface {
	Export(ctx context.Context, rm *metricdata.ResourceMetrics) error
}

// Sampler holds what it learnt of each container between looks.
type Sampler struct {
	Docker   Docker
	Exporter Exporter
	// Root is the host's cgroup v2 tree as this container sees it.
	Root string
	Now  func() time.Time
	Log  *slog.Logger

	mu       sync.Mutex
	driver   string
	known    map[string]*container
	warnedAt map[string]bool
	// noTree is whether the last look found no cgroup v2 tree at Root.
	noTree bool
}

type container struct {
	dir    string
	last   cgroupmem.Sample
	lastAt time.Time // when last was read
	read   bool
	// exports is how many times the exited container's final sample was
	// exported.
	exports int
}

// inspected is the part of `docker inspect` the sampler reads.
type inspected struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Config struct {
		Image  string            `json:"Image"`
		Env    []string          `json:"Env"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Running    bool   `json:"Running"`
		OOMKilled  bool   `json:"OOMKilled"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
}

// Tick takes one look: list, inspect, read, export. It returns how many
// containers it exported.
func (s *Sampler) Tick(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known == nil {
		s.known = map[string]*container{}
		s.warnedAt = map[string]bool{}
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	if !HostTree(s.Root) {
		if !s.noTree && s.Log != nil {
			s.Log.Error("no host cgroup tree: container memory is not sampled",
				"root", s.Root,
				"why", "the bind /sys/fs/cgroup:"+s.Root+":ro is missing from this container; "+
					"a bind declared after the swarm service was created reaches it only when the service is recreated")
		}
		s.noTree = true
		return 0, nil
	}
	if s.noTree && s.Log != nil {
		s.Log.Info("host cgroup tree found: sampling container memory", "root", s.Root)
	}
	s.noTree = false
	if s.driver == "" {
		if out, err := s.Docker.Run(ctx, []string{s.Docker.Binary(), "info", "--format", "{{.CgroupDriver}}"}); err == nil {
			s.driver = strings.TrimSpace(out)
		}
	}
	ids, err := s.list(ctx)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		s.known = map[string]*container{}
		return 0, nil
	}
	all, err := s.inspect(ctx, ids)
	if err != nil {
		return 0, err
	}
	at := now().UTC()
	listed := map[string]bool{}
	exported := 0
	for _, c := range all {
		if c.ID == "" || c.Config.Labels[AppNameLabel] == "" {
			continue
		}
		listed[c.ID] = true
		k := s.known[c.ID]
		if k == nil {
			k = &container{}
			s.known[c.ID] = k
		}
		if c.State.Running {
			if k.dir == "" {
				k.dir = cgroupmem.Locate(s.Root, c.ID, s.driver)
			}
			if k.dir == "" {
				s.warnOnce("no-cgroup:"+c.ID, "no cgroup found for a service container", "container", c.Name, "root", s.Root)
				continue
			}
			sample := cgroupmem.Read(k.dir)
			if sample.Current == nil && sample.Peak == nil {
				k.dir = "" // gone or moved: locate again next look
				continue
			}
			k.last, k.lastAt, k.read = sample, at, true
		}
		stamp := at
		if !c.State.Running {
			finished, _ := time.Parse(time.RFC3339Nano, c.State.FinishedAt)
			if finished.IsZero() || at.Sub(finished) > exitedFor || k.exports >= exitedExports {
				continue
			}
			if !k.read && !c.State.OOMKilled {
				continue
			}
			stamp = finished
			if k.read && k.lastAt.After(stamp) {
				stamp = k.lastAt
			}
			if stamp.After(at) {
				stamp = at
			}
		}
		sample := k.last
		if sample.Events == nil {
			sample.Events = map[string]int64{}
		}
		if !c.State.Running && c.State.OOMKilled && sample.Events["oom_kill"] < 1 {
			ev := make(map[string]int64, len(sample.Events)+1)
			for key, v := range sample.Events {
				ev[key] = v
			}
			ev["oom_kill"] = 1
			sample.Events = ev
		}
		rm := resourceOf(c, sample, stamp)
		if err := s.Exporter.Export(ctx, rm); err != nil {
			s.warnOnce("export", "container memory export failed", "error", err)
			continue
		}
		if !c.State.Running {
			k.exports++
		}
		exported++
	}
	for id := range s.known {
		if !listed[id] {
			delete(s.known, id)
		}
	}
	return exported, nil
}

// HostTree reports whether root is a cgroup v2 root: a directory holding
// cgroup.controllers.
func HostTree(root string) bool {
	if root == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(root, "cgroup.controllers"))
	return err == nil && fi.Mode().IsRegular()
}

func (s *Sampler) list(ctx context.Context) ([]string, error) {
	out, err := s.Docker.Run(ctx, []string{s.Docker.Binary(), "ps", "-a", "--no-trunc",
		"--filter", "label=" + AppNameLabel, "--format", "{{.ID}}"})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if id := strings.TrimSpace(line); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// inspect inspects ids in one call; when that fails (a container went
// between the listing and the inspect), one by one, leaving out the gone.
func (s *Sampler) inspect(ctx context.Context, ids []string) ([]inspected, error) {
	all, err := s.inspectAll(ctx, ids)
	if err == nil || len(ids) == 1 {
		return all, err
	}
	all = nil
	for _, id := range ids {
		one, err := s.inspectAll(ctx, []string{id})
		if err != nil {
			continue
		}
		all = append(all, one...)
	}
	return all, nil
}

func (s *Sampler) inspectAll(ctx context.Context, ids []string) ([]inspected, error) {
	argv := append([]string{s.Docker.Binary(), "inspect", "--type", "container"}, ids...)
	out, err := s.Docker.Run(ctx, argv)
	if err != nil {
		return nil, err
	}
	start := strings.Index(out, "[")
	if start < 0 {
		return nil, fmt.Errorf("containermem: docker inspect answered no JSON array")
	}
	var all []inspected
	if err := json.Unmarshal([]byte(out[start:]), &all); err != nil {
		return nil, fmt.Errorf("containermem: docker inspect: %w", err)
	}
	return all, nil
}

func (s *Sampler) warnOnce(key, msg string, args ...any) {
	if s.warnedAt[key] || s.Log == nil {
		return
	}
	s.warnedAt[key] = true
	s.Log.Warn(msg, args...)
}

// resourceOf is the OTLP resource and metrics of one container's sample.
func resourceOf(c inspected, sample cgroupmem.Sample, at time.Time) *metricdata.ResourceMetrics {
	attrs := identity(c)
	state := attribute.String("container.state", stateOf(c))
	attrs = append(attrs, state)
	started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
	if started.IsZero() || started.After(at) {
		started = at
	}
	var metrics []metricdata.Metrics
	gauge := func(name, desc string, v *int64) {
		if v == nil {
			return
		}
		metrics = append(metrics, metricdata.Metrics{
			Name: name, Description: desc, Unit: "By",
			Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{
				Attributes: attribute.NewSet(state), Time: at, Value: *v}}},
		})
	}
	gauge("container.memory.usage", "Memory of the container's cgroup (memory.current).", sample.Current)
	gauge("container.memory.peak", "Highest memory of the container's cgroup (memory.peak).", sample.Peak)
	gauge("container.memory.limit", "Memory limit of the container's cgroup (memory.max).", sample.Max)
	gauge("container.memory.anon", "Anonymous memory of the container's cgroup (memory.stat anon).", sample.Anon)
	gauge("container.memory.file", "Page cache of the container's cgroup (memory.stat file).", sample.File)
	var events []metricdata.DataPoint[int64]
	for _, e := range []string{"max", "oom", "oom_kill"} {
		if v, ok := sample.Events[e]; ok {
			events = append(events, metricdata.DataPoint[int64]{
				Attributes: attribute.NewSet(attribute.String("event", e), state),
				StartTime:  started, Time: at, Value: v,
			})
		}
	}
	if len(events) > 0 {
		metrics = append(metrics, metricdata.Metrics{
			Name: "container.memory.events", Unit: "{event}",
			Description: "memory.events of the container's cgroup: max (limit hit), oom, oom_kill.",
			Data:        metricdata.Sum[int64]{DataPoints: events, Temporality: metricdata.CumulativeTemporality, IsMonotonic: true},
		})
	}
	return &metricdata.ResourceMetrics{
		Resource:     resource.NewSchemaless(attrs...),
		ScopeMetrics: []metricdata.ScopeMetrics{{Scope: instrumentation.Scope{Name: scopeName}, Metrics: metrics}},
	}
}

// stateOf is the container's container.state.
func stateOf(c inspected) string {
	if c.State.Running {
		return StateRunning
	}
	return StateExited
}

// identity is the container's resource: the deployed service as it names
// itself, and the container.
func identity(c inspected) []attribute.KeyValue {
	deployed := map[string]string{}
	for _, e := range c.Config.Env {
		k, v, ok := strings.Cut(e, "=")
		if !ok || (k != "OTEL_RESOURCE_ATTRIBUTES" && k != "QUARKUS_OTEL_RESOURCE_ATTRIBUTES") {
			continue
		}
		for _, pair := range strings.Split(v, ",") {
			if ak, av, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && ak != "" && av != "" {
				if _, set := deployed[ak]; !set || k == "QUARKUS_OTEL_RESOURCE_ATTRIBUTES" {
					deployed[ak] = av
				}
			}
		}
	}
	version := deployed["service.version"]
	if version == "" {
		version = imageTag(c.Config.Image)
	}
	attrs := []attribute.KeyValue{
		attribute.String("service.name", c.Config.Labels[AppNameLabel]),
		attribute.String("container.id", c.ID),
		attribute.String("container.name", strings.TrimPrefix(c.Name, "/")),
	}
	if version != "" {
		attrs = append(attrs, attribute.String("service.version", version))
	}
	for _, k := range []string{"deployment.environment.name", "service.instance.id"} {
		if v := deployed[k]; v != "" {
			attrs = append(attrs, attribute.String(k, v))
		}
	}
	return attrs
}

// imageTag is the tag of an image reference (registry/repo:tag@sha256:...).
func imageTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	slash := strings.LastIndex(image, "/")
	if colon := strings.LastIndex(image, ":"); colon > slash {
		return image[colon+1:]
	}
	return ""
}
