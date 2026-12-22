package targets_test

import (
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// report is what lab's runner says of its CPUs (qits-4386): the load in its inventory, and its CPU
// use in as many usage frames as the mean needs.
func (f *offlineFleet) reportCPU(cores int, load, usePercent float64) {
	f.t.Helper()
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Node: &protocol.NodeFacts{CPUCount: &cores, CPULoad1: &load}})
	for i := 0; i < 6; i++ {
		f.svc.OnUsage(f.ctx, f.lab, protocol.NodeUsage{CPUBusyPercent: &usePercent, CPUCount: &cores})
	}
}

func (f *offlineFleet) detail(leaseID string) string {
	f.t.Helper()
	if l := f.leaseRow(leaseID); l.Detail != nil {
		return *l.Detail
	}
	return ""
}

// ws-proof on 2026-12-22 at 09:15Z: load 23.7 on 12 cores, 17 % CPU in use, its disk the limit.
func TestALeaseGrowsOnANodeWhoseLoadIsItsDisk(t *testing.T) {
	f := newOfflineFleet(t)
	step := f.idleRunning("step")
	f.reportCPU(12, 23.7, 17)
	f.resize(step, 320)
	f.pass()
	if got := f.granted(step); got != 320 {
		t.Fatalf("holds %d MB, want 320: %s", got, f.detail(step))
	}
	// A new request waits there as before: its checkout and image builds would write to that disk.
	if takes, err := f.svc.AllocTakesAnotherRequest(f.ctx, f.lab); err != nil || takes {
		t.Fatalf("takes a new request: %v %v", takes, err)
	}
}

func TestALeaseWaitsForBusyCPUsAndGrowsOnceTheyAreFree(t *testing.T) {
	f := newOfflineFleet(t)
	step := f.idleRunning("step")
	f.reportCPU(12, 23.7, 99)
	f.resize(step, 320)
	f.pass()
	if got, why := f.granted(step), f.detail(step); got != 0 || !strings.Contains(why, "CPUs are busy (99% in use") {
		t.Fatalf("holds %d MB: %q", got, why)
	}
	// The usage frames alone ask for the pass: the load of the last minute has not moved yet.
	free := 10.0
	for i := 0; i < 40; i++ {
		f.svc.OnUsage(f.ctx, f.lab, protocol.NodeUsage{CPUBusyPercent: &free})
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.granted(step) != 320 {
		if time.Now().After(deadline) {
			t.Fatalf("free CPUs asked for no pass: %q", f.detail(step))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestANodeWithoutCPUUseIsJudgedByItsLoad(t *testing.T) {
	f := newOfflineFleet(t)
	step := f.idleRunning("step")
	cores, load := 12, 23.7
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Node: &protocol.NodeFacts{CPUCount: &cores, CPULoad1: &load}})
	f.resize(step, 320)
	f.pass()
	if got, why := f.granted(step), f.detail(step); got != 0 || !strings.Contains(why, "CPUs are busy (load 23.7 on 12 cores)") {
		t.Fatalf("holds %d MB: %q", got, why)
	}
}

// The pressures reach the gauges from an inventory that says nothing else of the CPUs, and leave
// them with the next inventory that has none.
func TestAnInventorysPressuresAreReadUntilTheNextOne(t *testing.T) {
	f := newOfflineFleet(t)
	reading := func() targets.CPUReading {
		t.Helper()
		for _, r := range f.svc.CPUReadings(time.Now()) {
			if r.TargetID == f.lab {
				return r
			}
		}
		t.Fatal("no reading of lab")
		return targets.CPUReading{}
	}
	cpu, io := 3.5, 41.0
	f.svc.OnUsage(f.ctx, f.lab, protocol.NodeUsage{})
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Node: &protocol.NodeFacts{CPUPressureSomeAvg10: &cpu, IOPressureFullAvg60: &io}})
	if r := reading(); r.CPUPressurePercent == nil || *r.CPUPressurePercent != cpu || r.IOPressurePercent == nil || *r.IOPressurePercent != io {
		t.Fatalf("reading = %+v", r)
	}
	f.svc.OnInventory(f.ctx, f.lab, protocol.Inventory{Node: &protocol.NodeFacts{}})
	if r := reading(); r.CPUPressurePercent != nil || r.IOPressurePercent != nil {
		t.Fatalf("after an inventory without pressures: %+v", r)
	}
}
