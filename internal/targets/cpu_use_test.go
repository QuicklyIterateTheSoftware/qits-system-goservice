package targets

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

func cpuWithUse(cores int, load, use float64) CPUState {
	return CPUState{Cores: cores, Load: load, Use: &use}
}

func TestCPUBusyIsTheUseAndTheLoadOnlyWithoutOne(t *testing.T) {
	for _, c := range []struct {
		name         string
		cpu          CPUState
		busy, loaded bool
	}{
		{"ws-proof waits for its disk", cpuWithUse(12, 23.7, 17), false, true},
		{"ws-proof compiles", cpuWithUse(12, 22.4, 99.9), true, true},
		{"just below", cpuWithUse(12, 12, 89.9), false, true},
		{"busy before the load follows", cpuWithUse(12, 5, 95), true, false},
		{"idle", cpuWithUse(24, 2, 4), false, false},
		{"an older runner, loaded", CPUState{Cores: 12, Load: 23.7}, true, true},
		{"an older runner, idle", CPUState{Cores: 12, Load: 2}, false, false},
		{"no figures", CPUUnknown, false, false},
	} {
		if c.cpu.Busy() != c.busy || c.cpu.Loaded() != c.loaded {
			t.Errorf("%s: busy %v loaded %v, want %v %v", c.name, c.cpu.Busy(), c.cpu.Loaded(), c.busy, c.loaded)
		}
	}
}

func TestADiskBoundNodeTakesReleaseMemoryButNoImageBuildAndNoNewRequest(t *testing.T) {
	disk := allocNode(allocA, "ws-proof", 20000, 512, cpuWithUse(12, 23.7, 17))
	busy := allocNode(allocA, "ws-proof", 20000, 512, cpuWithUse(12, 23.7, 99))
	older := allocNode(allocA, "ws-proof", 20000, 512, CPUState{Cores: 12, Load: 23.7})

	if why := releaseRefusal(disk, apigen.SlotTypeRelease.String(), 320, 0); why != "" {
		t.Errorf("a growth on idle CPUs: %q", why)
	}
	const underLoad = "target ws-proof is under load, most likely waiting for its disk (load 23.7 on 12 cores, 17% CPU in use); this waits in the queue until the load is lower"
	if why := releaseRefusal(disk, apigen.SlotTypeImageBuild.String(), 4000, 0); why != underLoad {
		t.Errorf("an image build: %q", why)
	}
	if d := Allocate([]TargetSlots{disk}, []AllocRequest{allocImage(4000)}, nil)[0]; d.Granted() || d.Detail != underLoad {
		t.Errorf("an unpinned image build: %+v", d)
	}
	const cpusBusy = "target ws-proof's CPUs are busy (99% in use); this waits for one to be free"
	for _, st := range []SlotType{apigen.SlotTypeRelease.String(), apigen.SlotTypeImageBuild.String()} {
		if why := releaseRefusal(busy, st, 320, 0); why != cpusBusy {
			t.Errorf("%s on busy CPUs: %q", st, why)
		}
		if why := releaseRefusal(older, st, 320, 0); !strings.Contains(why, "CPUs are busy (load 23.7 on 12 cores)") {
			t.Errorf("%s on an older runner: %q", st, why)
		}
		if why := releaseRefusal(disk, st, 0, 0); why != "" {
			t.Errorf("%s that adds nothing: %q", st, why)
		}
	}
	for _, n := range []TargetSlots{disk, busy, older} {
		if TakesAnotherRequest(20000, n.Release.CPU, nil, 1000, nil) {
			t.Errorf("a new request goes to %+v", n.Release.CPU)
		}
	}
	// What can choose goes to the node whose disk is not behind, though its CPUs are busier.
	calm := allocNode(allocB, "workstation", 20000, 9000, cpuWithUse(24, 8, 40))
	for _, req := range []AllocRequest{allocBuild(320), allocImage(4000)} {
		if d := Allocate([]TargetSlots{disk, calm}, []AllocRequest{req}, nil)[0]; d.TargetID != allocB {
			t.Errorf("%s: %+v", req.Type, d)
		}
	}
}

func TestCPUUseIsTheMeanOfTheLastHalfMinute(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 23, 26, 0, time.UTC)
	s := &Service{}
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * 5 * time.Second) }
	record := func(i int, p float64) bool { return s.recordCPUUse("n", &p, at(i)) }

	if record(0, 26.3) || record(1, 25.8) || s.cpuUse("n", at(1)) != nil {
		t.Fatal("two samples are too few")
	}
	if !record(2, 24.5) {
		t.Fatal("the use became known: a pass")
	}
	// ws-proof as measured then: one sample of 100 % is not busy, half a minute of it is.
	busyFrom := -1
	for i, p := range []float64{23.4, 39.8, 34.5, 83.7, 99.8, 99.9, 100, 100, 100, 100} {
		flipped := record(3+i, p)
		if busy := *s.cpuUse("n", at(3+i)) >= CPUBusyPercent; busy != (busyFrom >= 0) {
			if !flipped {
				t.Fatal("a flip that asked for no pass")
			}
			busyFrom = 3 + i
		} else if flipped {
			t.Fatalf("sample %d: no flip", i)
		}
	}
	if busyFrom != 11 {
		t.Errorf("busy from sample %d, want 11", busyFrom)
	}
	if s.recordCPUUse("n", nil, at(13)) {
		t.Error("a frame without a share changes nothing")
	}
	if s.cpuUse("n", at(12).Add(CPUUseWindow+time.Second)) != nil {
		t.Error("figures of a runner that went silent do not count")
	}
	if s.cpuUse("other", at(12)) != nil {
		t.Error("another target has none")
	}
}

func TestCPUGaugesPutLoadAndUseSideBySide(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 15, 15, 0, time.UTC)
	cores, load, use := 12, 23.7, 17.0
	svc := &Service{
		usages: map[string]UsageSample{
			"983a0438": {CPUCount: &cores, SampledAt: now},
			"no-cpu":   {SampledAt: now},
			"offline":  {CPUCount: &cores, SampledAt: now.Add(-2 * time.Minute)},
		},
		usageNames: map[string]string{"983a0438": "ws-proof"},
	}
	svc.recordCPULoad("983a0438", &cores, &load)
	svc.recordCPULoad("offline", &cores, &load)
	for i := 3; i >= 0; i-- {
		svc.recordCPUUse("983a0438", &use, now.Add(-time.Duration(i)*5*time.Second))
	}
	got := cpuGauges(t, svc, now)
	if len(got) != 3 || got[MetricCPULoad+" ws-proof"] != 23.7 || got[MetricCPUCount+" ws-proof"] != 12 || got[MetricCPUUseRatio+" ws-proof"] != 0.17 {
		t.Fatalf("gauges = %v", got)
	}
}

func TestPressureGaugesExportOnlyWhatTheLastInventoryReported(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 15, 15, 0, time.UTC)
	cpu, io, zero := 12.5, 75.0, 0.0
	svc := &Service{usages: map[string]UsageSample{
		"both":    {SampledAt: now},
		"zero":    {SampledAt: now},
		"io-only": {SampledAt: now},
		"older":   {SampledAt: now},
		"offline": {SampledAt: now.Add(-StorageSampleMaxAge - time.Second)},
	}, usageNames: map[string]string{}}
	svc.recordPressure("both", &protocol.NodeFacts{CPUPressureSomeAvg10: &cpu, IOPressureFullAvg60: &io})
	svc.recordPressure("zero", &protocol.NodeFacts{CPUPressureSomeAvg10: &zero, IOPressureFullAvg60: &zero})
	svc.recordPressure("io-only", &protocol.NodeFacts{IOPressureFullAvg60: &io})
	svc.recordPressure("older", &protocol.NodeFacts{})
	svc.recordPressure("offline", &protocol.NodeFacts{CPUPressureSomeAvg10: &cpu, IOPressureFullAvg60: &io})
	want := map[string]float64{
		MetricCPUPressureSomeRatio + " both":   0.125,
		MetricIOPressureFullRatio + " both":    0.75,
		MetricCPUPressureSomeRatio + " zero":   0,
		MetricIOPressureFullRatio + " zero":    0,
		MetricIOPressureFullRatio + " io-only": 0.75,
	}
	if got := cpuGauges(t, svc, now); !maps.Equal(got, want) {
		t.Fatalf("gauges = %v, want %v", got, want)
	}

	// The next inventory leaves one out, and one without node facts leaves out both.
	svc.recordPressure("both", &protocol.NodeFacts{CPUPressureSomeAvg10: &cpu})
	svc.recordPressure("zero", nil)
	svc.recordPressure("io-only", &protocol.NodeFacts{})
	want = map[string]float64{MetricCPUPressureSomeRatio + " both": 0.125}
	if got := cpuGauges(t, svc, now); !maps.Equal(got, want) {
		t.Fatalf("after the next inventory: gauges = %v, want %v", got, want)
	}
}

// cpuGauges is one collection of svc's CPU gauges at now, by metric and target name.
func cpuGauges(t *testing.T, svc *Service, now time.Time) map[string]float64 {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer provider.Shutdown(context.Background())
	if _, err := svc.RegisterCPUGauges(provider.Meter("test"), func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			add := func(attrs attribute.Set, v float64) {
				name, _ := attrs.Value(attribute.Key(AttrTargetName))
				got[m.Name+" "+name.AsString()] = v
			}
			switch g := m.Data.(type) {
			case metricdata.Gauge[float64]:
				for _, dp := range g.DataPoints {
					add(dp.Attributes, dp.Value)
				}
			case metricdata.Gauge[int64]:
				for _, dp := range g.DataPoints {
					add(dp.Attributes, float64(dp.Value))
				}
			}
		}
	}
	return got
}
