package targets

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The wire views' mappers (TargetViews), and the storage gauges' registration when the meter
// refuses one.

func TestAllocALeaseViewCarriesItsAdoptionAndItsImageBuild(t *testing.T) {
	v := LeaseToView(store.Lease{
		ID:         "l1",
		Adopt:      []byte(`{"volume":"qits-rel-1"}`),
		ImageBuild: []byte(`{"commit":"abc","context":"docker"}`),
		Resolvers:  []byte(`["10.0.0.2"]`),
	})
	var adopt, ib map[string]any
	if err := json.Unmarshal(v.Adopt, &adopt); err != nil || adopt["volume"] != "qits-rel-1" {
		t.Fatalf("adopt %#v", v.Adopt)
	}
	if err := json.Unmarshal(v.ImageBuild, &ib); err != nil || ib["commit"] != "abc" || ib["context"] != "docker" {
		t.Fatalf("imageBuild %#v", v.ImageBuild)
	}
	if len(v.Resolvers) != 1 || v.Resolvers[0] != "10.0.0.2" {
		t.Fatalf("resolvers %v", v.Resolvers)
	}
	// Without either, both are null on the wire.
	if bare := LeaseToView(store.Lease{ID: "l2"}); string(bare.Adopt) != "null" || string(bare.ImageBuild) != "null" || bare.Resolvers == nil {
		t.Fatalf("bare %+v", bare)
	}
}

func TestAllocACommandViewNamesItsArgvAndItsEnvKeysNeverItsValues(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	wk, key, dir, det := "rel-qits-rr-1", "step-3", "/work", "exit 1"
	code, oom := int32(1), true
	v := LeaseExecToView(store.LeaseExec{
		ID: "e1", LeaseID: "l1", WorkKey: &wk, Argv: []byte(`["mvn","-B","verify"]`), EnvKeys: []byte(`["TOKEN"]`),
		Workdir: &dir, StartKey: &key, State: "EXITED", ExitCode: &code, OomKilled: &oom, Detail: &det,
		CreatedAt: now, StartedAt: &now, EndedAt: &now,
	})
	if v.ID != "e1" || v.LeaseID != "l1" || *v.WorkKey != wk || len(v.Argv) != 3 || v.Argv[2] != "verify" ||
		len(v.EnvKeys) != 1 || v.EnvKeys[0] != "TOKEN" || *v.Workdir != dir || *v.Key != key || v.State != apigen.LeaseExecStateExited ||
		*v.ExitCode != 1 || !*v.OomKilled || *v.Detail != det || !v.CreatedAt.Equal(now) || !v.StartedAt.Equal(now) || !v.EndedAt.Equal(now) {
		t.Fatalf("%+v", v)
	}
	// Nothing stored: empty lists, never null.
	if bare := LeaseExecToView(store.LeaseExec{ID: "e2"}); bare.Argv == nil || len(bare.Argv) != 0 || bare.EnvKeys == nil {
		t.Fatalf("bare %+v", bare)
	}
}

func TestAllocACapabilityTextIsReadOnlyFromAnObjectWithAText(t *testing.T) {
	if got := capabilityText([]byte(`{"docker":"27.1"}`), "docker"); got == nil || *got != "27.1" {
		t.Fatalf("%v", got)
	}
	for _, caps := range []string{``, `not json`, `{"docker":""}`, `{"docker":true}`, `{}`} {
		if got := capabilityText([]byte(caps), "docker"); got != nil {
			t.Errorf("%q: %q", caps, *got)
		}
	}
}

func TestAllocTwoTargetsOfOneNameAreReadInTheOrderOfTheirIds(t *testing.T) {
	now := time.Now()
	used, total := int64(1), int64(10)
	s := &Service{
		usages: map[string]UsageSample{
			"b-id": {DiskUsedBytes: &used, DiskTotalBytes: &total, SampledAt: now},
			"a-id": {DiskUsedBytes: &used, DiskTotalBytes: &total, SampledAt: now},
		},
		usageNames: map[string]string{"a-id": "lab", "b-id": "lab"},
	}
	got := s.StorageReadings(now)
	if len(got) != 2 || got[0].TargetID != "a-id" || got[1].TargetID != "b-id" {
		t.Fatalf("%+v", got)
	}
}

// allocRefusingMeter refuses the gauge named refuse and answers every other one as noop does.
type allocRefusingMeter struct {
	noop.Meter
	refuse string
}

var allocErrMeter = errors.New("refused by the test")

func (m allocRefusingMeter) Int64ObservableGauge(name string, opts ...metric.Int64ObservableGaugeOption) (metric.Int64ObservableGauge, error) {
	if name == m.refuse {
		return nil, allocErrMeter
	}
	return m.Meter.Int64ObservableGauge(name, opts...)
}

func (m allocRefusingMeter) Float64ObservableGauge(name string, opts ...metric.Float64ObservableGaugeOption) (metric.Float64ObservableGauge, error) {
	if name == m.refuse {
		return nil, allocErrMeter
	}
	return m.Meter.Float64ObservableGauge(name, opts...)
}

func TestAllocTheStorageGaugesAreNotRegisteredWhenTheMeterRefusesOne(t *testing.T) {
	s := &Service{}
	for _, name := range []string{MetricStorageFree, MetricStorageUsed, MetricStorageTotal, MetricStorageFreeRatio, MetricStorageFreeMin, MetricStorageFreeRatioMin} {
		reg, err := s.RegisterStorageGauges(allocRefusingMeter{refuse: name}, nil)
		if !errors.Is(err, allocErrMeter) || reg != nil {
			t.Errorf("%s refused: %v %v", name, reg, err)
		}
	}
	if reg, err := s.RegisterStorageGauges(allocRefusingMeter{}, nil); err != nil || reg == nil {
		t.Fatalf("none refused: %v %v", reg, err)
	}
}
