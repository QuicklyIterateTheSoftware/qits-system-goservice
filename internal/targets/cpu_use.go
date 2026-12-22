package targets

import (
	"context"
	"math"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// What a target's CPUs do (qits-4386). A runner reports two figures of its host: the share of CPU
// time in use since its sample before, every 5 seconds, with waiting for a disk counted as idle;
// and the load average of a minute, which on Linux counts what waits for a disk like what waits
// for a CPU. On 2026-12-22 ws-proof had a load of 23.7 on 12 cores with 17 % of its CPU in use, so
// the load alone held small steps back from idle CPUs. The use says whether the CPUs are busy.
//
// One sample is jumpy (25 % to 100 % within 10 seconds), so the rule reads the mean of
// CPUUseWindow, and only once it has CPUUseMinSamples.
const (
	CPUUseWindow     = 30 * time.Second
	CPUUseMinSamples = 3
	// CPUBusyPercent is the mean use from which a target's CPUs are busy. A mean of 30 seconds
	// seldom reaches 100 %, even with more work than cores.
	CPUBusyPercent = 90.0
)

type cpuSample struct {
	percent float64
	at      time.Time
}

// cpuReport is what one target's runner reported of its CPUs, in memory only.
type cpuReport struct {
	samples []cpuSample
	cores   *int
	load    *float64
	// cpuPressure and ioPressure are in percent, of the last inventory; nil when it had none. Only
	// the gauges read them, not the placement.
	cpuPressure *float64
	ioPressure  *float64
}

// use is the mean CPU use in percent at now; nil with too few samples, or when the newest is older
// than CPUUseWindow. While frames arrive it moves only with one, so recordCPUUse sees every change.
func (r *cpuReport) use(now time.Time) *float64 {
	n := len(r.samples)
	if n < CPUUseMinSamples || now.Sub(r.samples[n-1].at) > CPUUseWindow {
		return nil
	}
	sum := 0.0
	for _, s := range r.samples {
		sum += s.percent
	}
	mean := sum / float64(n)
	return &mean
}

func (s *Service) cpuReportLocked(targetID string) *cpuReport {
	if s.cpus == nil {
		s.cpus = map[string]*cpuReport{}
	}
	r := s.cpus[targetID]
	if r == nil {
		r = &cpuReport{}
		s.cpus[targetID] = r
	}
	return r
}

// recordCPUUse keeps a usage frame's CPU share. It says whether what the rule reads of it changed:
// busy, not busy, or unknown.
func (s *Service) recordCPUUse(targetID string, percent *float64, at time.Time) bool {
	if percent == nil || math.IsNaN(*percent) {
		return false
	}
	s.cpuMu.Lock()
	defer s.cpuMu.Unlock()
	r := s.cpuReportLocked(targetID)
	before := r.use(at)
	kept := make([]cpuSample, 0, len(r.samples)+1)
	for _, c := range r.samples {
		if at.Sub(c.at) < CPUUseWindow {
			kept = append(kept, c)
		}
	}
	r.samples = append(kept, cpuSample{percent: min(max(*percent, 0), 100), at: at})
	after := r.use(at)
	if before == nil || after == nil {
		return (before == nil) != (after == nil)
	}
	return (*before >= CPUBusyPercent) != (*after >= CPUBusyPercent)
}

func (s *Service) recordCPULoad(targetID string, cores *int, load *float64) {
	s.cpuMu.Lock()
	defer s.cpuMu.Unlock()
	r := s.cpuReportLocked(targetID)
	r.cores, r.load = cores, load
}

// recordPressure keeps the pressures of an inventory's node, nil when the inventory has no node
// facts. A pressure it leaves out is unknown from then on.
func (s *Service) recordPressure(targetID string, node *protocol.NodeFacts) {
	var cpu, io *float64
	if node != nil {
		cpu, io = node.CPUPressureSomeAvg10, node.IOPressureFullAvg60
	}
	s.cpuMu.Lock()
	defer s.cpuMu.Unlock()
	r := s.cpuReportLocked(targetID)
	r.cpuPressure, r.ioPressure = cpu, io
}

// cpuUse is targetID's mean CPU use now, nil when unknown.
func (s *Service) cpuUse(targetID string, now time.Time) *float64 {
	s.cpuMu.Lock()
	defer s.cpuMu.Unlock()
	if r := s.cpus[targetID]; r != nil {
		return r.use(now)
	}
	return nil
}

// cpuOf is what t's runner last reported of its CPUs: the load of its row, the use of its frames.
func (s *Service) cpuOf(t store.Target) CPUState {
	var cores *int
	if t.CpuCount != nil {
		v := int(*t.CpuCount)
		cores = &v
	}
	return CPUOf(cores, t.CpuLoad).WithUse(s.cpuUse(t.ID, time.Now().UTC()))
}

// CPU gauges (qits-4386), per target with target.name and target.id, side by side: a load far
// above the cores with little use is work that waits for a disk. Only a target whose usage frames
// arrive counts, as for the storage gauges. The pressures are the kernel's own (PSI), as the last
// inventory reported them; a target whose runner or node reports none has no such series.
//
//	qits.target.cpu.load                 load average of one minute, as last reported (it moves in steps of 0.5)
//	qits.target.cpu.count                online CPUs
//	qits.target.cpu.use.ratio            share of CPU time in use, 0..1: the mean the placement rule reads
//	qits.target.cpu.pressure.some.ratio  share of the last 10 s in which some process waited for a CPU, 0..1
//	qits.target.io.pressure.full.ratio   share of the last 60 s in which all processes waited for a disk, 0..1
const (
	MetricCPULoad              = "qits.target.cpu.load"
	MetricCPUCount             = "qits.target.cpu.count"
	MetricCPUUseRatio          = "qits.target.cpu.use.ratio"
	MetricCPUPressureSomeRatio = "qits.target.cpu.pressure.some.ratio"
	MetricIOPressureFullRatio  = "qits.target.io.pressure.full.ratio"
)

// CPUReading is one target's CPUs as its runner last reported them; a figure it does not report is nil.
type CPUReading struct {
	TargetID   string
	TargetName string
	Cores      *int
	Load       *float64
	UsePercent *float64
	// CPUPressurePercent and IOPressurePercent are the pressures of the last inventory.
	CPUPressurePercent *float64
	IOPressurePercent  *float64
}

// CPUReadings: every target with a usage sample younger than StorageSampleMaxAge at now, by name.
func (s *Service) CPUReadings(now time.Time) []CPUReading {
	s.usageMu.Lock()
	out := make([]CPUReading, 0, len(s.usages))
	for id, u := range s.usages {
		if now.Sub(u.SampledAt) > StorageSampleMaxAge {
			continue
		}
		name := s.usageNames[id]
		if name == "" {
			name = id
		}
		out = append(out, CPUReading{TargetID: id, TargetName: name, Cores: u.CPUCount})
	}
	s.usageMu.Unlock()

	s.cpuMu.Lock()
	for i := range out {
		if r := s.cpus[out[i].TargetID]; r != nil {
			out[i].Load, out[i].UsePercent = r.load, r.use(now)
			out[i].CPUPressurePercent, out[i].IOPressurePercent = r.cpuPressure, r.ioPressure
			if out[i].Cores == nil {
				out[i].Cores = r.cores
			}
		}
	}
	s.cpuMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].TargetName != out[j].TargetName {
			return out[i].TargetName < out[j].TargetName
		}
		return out[i].TargetID < out[j].TargetID
	})
	return out
}

// RegisterCPUGauges registers the CPU gauges on meter, observed from CPUReadings at every
// collection. now defaults to time.Now.
func (s *Service) RegisterCPUGauges(meter metric.Meter, now func() time.Time) (metric.Registration, error) {
	if now == nil {
		now = time.Now
	}
	load, err := meter.Float64ObservableGauge(MetricCPULoad, metric.WithUnit("1"),
		metric.WithDescription("Load average of one minute, per target; it counts what waits for a disk too"))
	if err != nil {
		return nil, err
	}
	count, err := meter.Int64ObservableGauge(MetricCPUCount, metric.WithUnit("{cpu}"),
		metric.WithDescription("Online CPUs, per target"))
	if err != nil {
		return nil, err
	}
	use, err := meter.Float64ObservableGauge(MetricCPUUseRatio, metric.WithUnit("1"),
		metric.WithDescription("Share of CPU time in use over the last 30 seconds, per target; waiting for a disk is not use"))
	if err != nil {
		return nil, err
	}
	cpuPressure, err := meter.Float64ObservableGauge(MetricCPUPressureSomeRatio, metric.WithUnit("1"),
		metric.WithDescription("Share of time in which at least one process waited for a CPU, average of 10 seconds, per target"))
	if err != nil {
		return nil, err
	}
	ioPressure, err := meter.Float64ObservableGauge(MetricIOPressureFullRatio, metric.WithUnit("1"),
		metric.WithDescription("Share of time in which all processes with work to do waited for a disk, average of 60 seconds, per target"))
	if err != nil {
		return nil, err
	}
	return meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for _, r := range s.CPUReadings(now()) {
			attrs := metric.WithAttributes(
				attribute.String(AttrTargetName, r.TargetName),
				attribute.String(AttrTargetID, r.TargetID))
			if r.Load != nil {
				o.ObserveFloat64(load, *r.Load, attrs)
			}
			if r.Cores != nil {
				o.ObserveInt64(count, int64(*r.Cores), attrs)
			}
			if r.UsePercent != nil {
				o.ObserveFloat64(use, *r.UsePercent/100, attrs)
			}
			if r.CPUPressurePercent != nil {
				o.ObserveFloat64(cpuPressure, *r.CPUPressurePercent/100, attrs)
			}
			if r.IOPressurePercent != nil {
				o.ObserveFloat64(ioPressure, *r.IOPressurePercent/100, attrs)
			}
		}
		return nil
	}, load, count, use, cpuPressure, ioPressure)
}
