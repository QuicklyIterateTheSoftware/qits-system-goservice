package targets

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const gib = int64(1) << 30

func storageService(now time.Time) *Service {
	i64 := func(v int64) *int64 { return &v }
	return &Service{
		usages: map[string]UsageSample{
			// The platform host at 13:55Z on 2026-12-20: 7.4 GiB free of 149.9.
			"d2616b57": {DiskUsedBytes: i64(1425 * gib / 10), DiskTotalBytes: i64(1499 * gib / 10), SampledAt: now.Add(-3 * time.Second)},
			"28272007": {DiskUsedBytes: i64(391 * gib), DiskTotalBytes: i64(1007 * gib), SampledAt: now.Add(-2 * time.Second)},
			// A small disk: more free share than localhost, fewer bytes than the workstation.
			"01a25641": {DiskUsedBytes: i64(47 * gib), DiskTotalBytes: i64(233 * gib), SampledAt: now},
			// Offline for two minutes: its last figure no longer counts.
			"983a0438": {DiskUsedBytes: i64(600 * gib), DiskTotalBytes: i64(604 * gib), SampledAt: now.Add(-2 * time.Minute)},
			// No disk figure.
			"no-disk": {SampledAt: now},
		},
		usageNames: map[string]string{
			"d2616b57": "localhost",
			"28272007": "workstation",
			"983a0438": "ws-proof",
		},
	}
}

func TestStorageReadingsAreTheFreshSamplesWithBothDiskFiguresByName(t *testing.T) {
	now := time.Date(2026, 12, 20, 13, 55, 0, 0, time.UTC)
	got := storageService(now).StorageReadings(now)
	if len(got) != 3 {
		t.Fatalf("readings = %+v", got)
	}
	// An unknown name is the id; sorted by name.
	if got[0].TargetName != "01a25641" || got[1].TargetName != "localhost" || got[2].TargetName != "workstation" {
		t.Fatalf("order = %s, %s, %s", got[0].TargetName, got[1].TargetName, got[2].TargetName)
	}
	host := got[1]
	if host.TargetID != "d2616b57" || host.TotalBytes != 1499*gib/10 || host.FreeBytes != host.TotalBytes-host.UsedBytes {
		t.Errorf("localhost = %+v", host)
	}
	if host.FreeRatio < 0.049 || host.FreeRatio > 0.050 {
		t.Errorf("localhost free ratio = %v", host.FreeRatio)
	}

	byBytes, byRatio, ok := LowestStorage(got)
	if !ok || byBytes.TargetName != "localhost" || byRatio.TargetName != "localhost" {
		t.Errorf("lowest = %s / %s", byBytes.TargetName, byRatio.TargetName)
	}
	if _, _, ok := LowestStorage(nil); ok {
		t.Error("no reading, no lowest")
	}
}

func TestLowestStorageJudgesBytesAndShareApart(t *testing.T) {
	readings := []StorageReading{
		{TargetName: "big", FreeBytes: 30 * gib, FreeRatio: 0.03},
		{TargetName: "small", FreeBytes: 10 * gib, FreeRatio: 0.40},
	}
	byBytes, byRatio, _ := LowestStorage(readings)
	if byBytes.TargetName != "small" || byRatio.TargetName != "big" {
		t.Errorf("lowest = %s by bytes, %s by share", byBytes.TargetName, byRatio.TargetName)
	}
}

func TestStorageGaugesExportEveryTargetAndTheLowestAsOneSeries(t *testing.T) {
	now := time.Date(2026, 12, 20, 13, 55, 0, 0, time.UTC)
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer provider.Shutdown(context.Background())
	if _, err := storageService(now).RegisterStorageGauges(provider.Meter("test"), func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	metrics := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			metrics[m.Name] = m
		}
	}
	for _, name := range []string{MetricStorageFree, MetricStorageUsed, MetricStorageTotal} {
		g, ok := metrics[name].Data.(metricdata.Gauge[int64])
		if !ok || len(g.DataPoints) != 3 {
			t.Fatalf("%s = %+v", name, metrics[name])
		}
	}
	free := metrics[MetricStorageFree].Data.(metricdata.Gauge[int64])
	var hostFree int64 = -1
	for _, dp := range free.DataPoints {
		if v, _ := dp.Attributes.Value(attribute.Key(AttrTargetName)); v.AsString() == "localhost" {
			if id, _ := dp.Attributes.Value(attribute.Key(AttrTargetID)); id.AsString() != "d2616b57" {
				t.Errorf("target.id = %q", id.AsString())
			}
			hostFree = dp.Value
		}
	}
	if hostFree != 74*gib/10 {
		t.Errorf("localhost free = %d, want %d", hostFree, 74*gib/10)
	}
	if metrics[MetricStorageFree].Unit != "By" || metrics[MetricStorageFreeRatio].Unit != "1" {
		t.Errorf("units = %q, %q", metrics[MetricStorageFree].Unit, metrics[MetricStorageFreeRatio].Unit)
	}
	if r, ok := metrics[MetricStorageFreeRatio].Data.(metricdata.Gauge[float64]); !ok || len(r.DataPoints) != 3 {
		t.Fatalf("ratio = %+v", metrics[MetricStorageFreeRatio])
	}

	minFree, ok := metrics[MetricStorageFreeMin].Data.(metricdata.Gauge[int64])
	if !ok || len(minFree.DataPoints) != 1 || minFree.DataPoints[0].Value != 74*gib/10 || minFree.DataPoints[0].Attributes.Len() != 0 {
		t.Errorf("free.min = %+v", metrics[MetricStorageFreeMin])
	}
	minRatio, ok := metrics[MetricStorageFreeRatioMin].Data.(metricdata.Gauge[float64])
	if !ok || len(minRatio.DataPoints) != 1 || minRatio.DataPoints[0].Value > 0.05 {
		t.Errorf("free.ratio.min = %+v", metrics[MetricStorageFreeRatioMin])
	}
}

func TestStorageGaugesExportNothingWithoutAFreshSample(t *testing.T) {
	now := time.Date(2026, 12, 20, 13, 55, 0, 0, time.UTC)
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer provider.Shutdown(context.Background())
	svc := &Service{usages: map[string]UsageSample{}, usageNames: map[string]string{}}
	if _, err := svc.RegisterStorageGauges(provider.Meter("test"), func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if g, ok := m.Data.(metricdata.Gauge[int64]); ok && len(g.DataPoints) > 0 {
				t.Errorf("%s has points: %+v", m.Name, g.DataPoints)
			}
		}
	}
}

func TestUsageIsPublishedOnAMoveAndAtLeastOncePerHeartbeat(t *testing.T) {
	at := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	i64 := func(v int64) *int64 { return &v }
	cpu := func(v float64) *float64 { return &v }
	prev := publishedUsage{sample: UsageSample{CPUBusyPercent: cpu(10), DiskUsedBytes: i64(100 * gib)}, at: at}
	same := UsageSample{CPUBusyPercent: cpu(10.2), DiskUsedBytes: i64(100 * gib)}
	moved := UsageSample{CPUBusyPercent: cpu(10), DiskUsedBytes: i64(101 * gib)}
	interval, heartbeat := 5*time.Second, 5*time.Minute

	if !usageDue(false, publishedUsage{}, same, at, interval, heartbeat) {
		t.Error("the first sample is published")
	}
	if usageDue(true, prev, moved, at.Add(4*time.Second), interval, heartbeat) {
		t.Error("not within the publish interval")
	}
	if !usageDue(true, prev, moved, at.Add(5*time.Second), interval, heartbeat) {
		t.Error("a move after the interval is published")
	}
	if usageDue(true, prev, same, at.Add(4*time.Minute), interval, heartbeat) {
		t.Error("nothing moved, heartbeat not due")
	}
	if !usageDue(true, prev, same, at.Add(5*time.Minute), interval, heartbeat) {
		t.Error("the heartbeat publishes even when nothing moved")
	}
	if usageDue(true, prev, same, at.Add(time.Hour), interval, 0) {
		t.Error("a heartbeat of 0 publishes only on a move")
	}
}
