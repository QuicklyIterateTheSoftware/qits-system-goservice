package targets

import (
	"context"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Storage gauges (qits-4266). Every runner reports the disk docker keeps its data on in its usage
// frame every 5 seconds (used and total bytes, RecordUsage); qits-system-go exports what it holds
// as gauges through the service's own telemetry (golib telemetry, every 60 seconds), so
// qits-observability shows each target's disk over time and a metric rule can warn before one is
// full. On 2026-12-20 the platform host's disk filled and every Postgres there refused writes,
// with nothing to warn and no history to read afterwards.
//
// Per target, with target.name and target.id:
//
//	qits.target.storage.free        bytes free (total less used)
//	qits.target.storage.used        bytes used
//	qits.target.storage.total       bytes in all
//	qits.target.storage.free.ratio  free / total, 0..1
//
// And one series each, with no attribute, for the target with the least room, which the metric
// rules in .config/qits/observability.yml read: a rule pools every series of its metric, so a
// per-target gauge alone could only ever judge all targets together. Which target it is, the
// per-target gauges say. No attribute, so the series stays one when the lowest target changes.
//
//	qits.targets.storage.free.min        the lowest free bytes of any target
//	qits.targets.storage.free.ratio.min  the lowest free ratio of any target
//
// Only a sample younger than StorageSampleMaxAge counts: a target that stopped reporting (it is
// offline) drops out rather than repeating its last figure.
const (
	MetricStorageFree         = "qits.target.storage.free"
	MetricStorageUsed         = "qits.target.storage.used"
	MetricStorageTotal        = "qits.target.storage.total"
	MetricStorageFreeRatio    = "qits.target.storage.free.ratio"
	MetricStorageFreeMin      = "qits.targets.storage.free.min"
	MetricStorageFreeRatioMin = "qits.targets.storage.free.ratio.min"

	AttrTargetName = "target.name"
	AttrTargetID   = "target.id"

	StorageSampleMaxAge = time.Minute
)

// StorageReading is one target's disk as its runner last reported it.
type StorageReading struct {
	TargetID   string
	TargetName string
	UsedBytes  int64
	TotalBytes int64
	FreeBytes  int64
	FreeRatio  float64
	SampledAt  time.Time
}

// StorageReadings: every target whose latest usage sample carries both disk figures and is
// younger than StorageSampleMaxAge at now, by name. A target whose name is not known yet is named
// by its id.
func (s *Service) StorageReadings(now time.Time) []StorageReading {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	out := make([]StorageReading, 0, len(s.usages))
	for id, u := range s.usages {
		if u.DiskUsedBytes == nil || u.DiskTotalBytes == nil || *u.DiskTotalBytes <= 0 {
			continue
		}
		if now.Sub(u.SampledAt) > StorageSampleMaxAge {
			continue
		}
		total := *u.DiskTotalBytes
		used := min(max(*u.DiskUsedBytes, 0), total)
		name := s.usageNames[id]
		if name == "" {
			name = id
		}
		out = append(out, StorageReading{
			TargetID:   id,
			TargetName: name,
			UsedBytes:  used,
			TotalBytes: total,
			FreeBytes:  total - used,
			FreeRatio:  float64(total-used) / float64(total),
			SampledAt:  u.SampledAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TargetName != out[j].TargetName {
			return out[i].TargetName < out[j].TargetName
		}
		return out[i].TargetID < out[j].TargetID
	})
	return out
}

// LowestStorage: the reading with the fewest free bytes and the one with the lowest free ratio;
// ok is false when there is none. Ties go to the first by name.
func LowestStorage(readings []StorageReading) (byBytes, byRatio StorageReading, ok bool) {
	if len(readings) == 0 {
		return StorageReading{}, StorageReading{}, false
	}
	byBytes, byRatio = readings[0], readings[0]
	for _, r := range readings[1:] {
		if r.FreeBytes < byBytes.FreeBytes {
			byBytes = r
		}
		if r.FreeRatio < byRatio.FreeRatio {
			byRatio = r
		}
	}
	return byBytes, byRatio, true
}

// RegisterStorageGauges registers the storage gauges on meter, observed from StorageReadings at
// every collection. now defaults to time.Now.
func (s *Service) RegisterStorageGauges(meter metric.Meter, now func() time.Time) (metric.Registration, error) {
	if now == nil {
		now = time.Now
	}
	free, err := meter.Int64ObservableGauge(MetricStorageFree, metric.WithUnit("By"),
		metric.WithDescription("Bytes free on the disk docker keeps its data on, per target"))
	if err != nil {
		return nil, err
	}
	used, err := meter.Int64ObservableGauge(MetricStorageUsed, metric.WithUnit("By"),
		metric.WithDescription("Bytes used on the disk docker keeps its data on, per target"))
	if err != nil {
		return nil, err
	}
	total, err := meter.Int64ObservableGauge(MetricStorageTotal, metric.WithUnit("By"),
		metric.WithDescription("Size of the disk docker keeps its data on, per target"))
	if err != nil {
		return nil, err
	}
	ratio, err := meter.Float64ObservableGauge(MetricStorageFreeRatio, metric.WithUnit("1"),
		metric.WithDescription("Share of the disk docker keeps its data on that is free, per target"))
	if err != nil {
		return nil, err
	}
	freeMin, err := meter.Int64ObservableGauge(MetricStorageFreeMin, metric.WithUnit("By"),
		metric.WithDescription("The fewest bytes free on any target's disk"))
	if err != nil {
		return nil, err
	}
	ratioMin, err := meter.Float64ObservableGauge(MetricStorageFreeRatioMin, metric.WithUnit("1"),
		metric.WithDescription("The lowest free share of any target's disk"))
	if err != nil {
		return nil, err
	}
	return meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		readings := s.StorageReadings(now())
		for _, r := range readings {
			attrs := metric.WithAttributes(
				attribute.String(AttrTargetName, r.TargetName),
				attribute.String(AttrTargetID, r.TargetID))
			o.ObserveInt64(free, r.FreeBytes, attrs)
			o.ObserveInt64(used, r.UsedBytes, attrs)
			o.ObserveInt64(total, r.TotalBytes, attrs)
			o.ObserveFloat64(ratio, r.FreeRatio, attrs)
		}
		if byBytes, byRatio, ok := LowestStorage(readings); ok {
			o.ObserveInt64(freeMin, byBytes.FreeBytes)
			o.ObserveFloat64(ratioMin, byRatio.FreeRatio)
		}
		return nil
	}, free, used, total, ratio, freeMin, ratioMin)
}
