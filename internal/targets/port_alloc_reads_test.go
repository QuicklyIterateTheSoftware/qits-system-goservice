package targets_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The reads a hold, a lease and a settings change ask of the allocation (TargetAllocation), and
// what each answers when the database fails it.

const allocGiB = int64(1024 * 1024 * 1024)

func TestAllocWhetherATargetTakesItsRequest(t *testing.T) {
	f := newOfflineFleet(t)
	if takes, err := f.svc.AllocTakesItsRequest(f.ctx, admitRelease, "rel-none"); err != nil || !takes {
		t.Fatalf("a key with no volume: %v %v", takes, err)
	}
	// A volume a live lease mounts counts on its target already.
	mounted := "rel-qits-rr-20"
	f.allocVolume(mounted, f.lab, 0)
	f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "m-c1", state: "QUEUED", workKey: &mounted, releaseMB: allocI32(0)})
	if takes, err := f.svc.AllocTakesItsRequest(f.ctx, admitRelease, mounted); err != nil || !takes {
		t.Fatalf("mounted: %v %v", takes, err)
	}
	// A volume that waited at a gate counts nowhere: it runs only where one more request is taken.
	gated := "rel-qits-rr-21"
	f.allocVolume(gated, f.lab, 0)
	if takes, err := f.svc.AllocTakesItsRequest(f.ctx, admitRelease, gated); err != nil || !takes {
		t.Fatalf("lab takes one more: %v %v", takes, err)
	}
	f.allocExec("update target set cpu_count=4, cpu_load=9.5 where id=$1", f.lab)
	if takes, err := f.svc.AllocTakesItsRequest(f.ctx, admitRelease, gated); err != nil || takes {
		t.Fatalf("lab's CPUs are busy: %v %v", takes, err)
	}
	if takes, err := f.svc.AllocTakesAnotherRequest(f.ctx, f.lab); err != nil || takes {
		t.Fatalf("busy: %v %v", takes, err)
	}
	if takes, err := f.svc.AllocTakesAnotherRequest(f.ctx, ids.New().String()); err != nil || takes {
		t.Fatalf("an unknown target takes nothing: %v %v", takes, err)
	}
	// The target view counts its CPUs too.
	v, err := f.svc.GetTargetView(f.ctx, f.lab)
	if err != nil || v.ReleaseMemory == nil || v.ReleaseMemory.RequestsFree != 0 || v.ReleaseMemory.Provisioned != 1 {
		t.Fatalf("view %+v %v", v.ReleaseMemory, err)
	}
}

func TestAllocWhetherAnyTargetOffersReleaseMemoryAndWithWhichCapabilities(t *testing.T) {
	f := newOfflineFleet(t)
	box := f.target("box", 0)
	if any, err := f.svc.AllocAnyReleaseTarget(f.ctx); err != nil || !any {
		t.Fatalf("lab offers release memory: %v %v", any, err)
	}
	waits, err := f.svc.AllocWaitsForCapabilities(f.ctx, []string{"kvm"})
	if err != nil || waits != "waits for a target with kvm (connected: lab-2=no, lab=no)" {
		t.Fatalf("waits %q %v", waits, err)
	}
	f.allocExec(`update target set capabilities='{"kvm":true}'::jsonb where id=$1`, f.lab2)
	if waits, err := f.svc.AllocWaitsForCapabilities(f.ctx, []string{"kvm"}); err != nil || waits != "" {
		t.Fatalf("lab-2 has kvm: %q %v", waits, err)
	}
	if got, err := f.svc.AllocVolumeTarget(f.ctx, nil, []string{"kvm"}); err != nil || got != f.lab2 {
		t.Fatalf("a kvm volume goes to lab-2: %s %v", got, err)
	}
	if got, err := f.svc.AllocVolumeTarget(f.ctx, map[string]bool{f.lab2: true}, nil); err != nil || got != f.lab {
		t.Fatalf("lab-2 excluded: %s %v", got, err)
	}
	if got, err := f.svc.AllocVolumeTarget(f.ctx, map[string]bool{f.lab2: true}, []string{"kvm"}); err != nil || got != "" {
		t.Fatalf("no capable target: %s %v", got, err)
	}
	f.drop(f.lab2)
	f.allocExec("update target set max_release_memory=null where id=$1", f.lab)
	if any, err := f.svc.AllocAnyReleaseTarget(f.ctx); err != nil || any {
		t.Fatalf("no connected target offers release memory: %v %v", any, err)
	}
	if waits, _ := f.svc.AllocWaitsForCapabilities(f.ctx, []string{"kvm"}); waits != "waits for a target with kvm (connected: none)" {
		t.Fatalf("waits %q", waits)
	}
	_ = box
}

func TestAllocTheSlotsATargetsMemoryHolds(t *testing.T) {
	f := newOfflineFleet(t)
	box := f.target("box", 0)
	// No memory reported: the slots are what the runner said.
	if moved, total, err := f.svc.AllocRecalculate(f.ctx, box); err != nil || moved || total != 4 {
		t.Fatalf("no memory: %v %d %v", moved, total, err)
	}
	// 16 GiB less 2 GiB reserved, desks last granted at 6g: two.
	f.allocExec("update target set memory_total_bytes=$2, node_memory_reserve_bytes=$3, login_claude='PRESENT' where id=$1", box, 16*allocGiB, 2*allocGiB)
	f.allocLease(allocLeaseSpec{slot: "WORKSPACE", reserved: true, owner: "qits-workspaces", ownerRef: "d1", state: "RUNNING", target: &box, spec: `{"image":"x","limits":{"memory":"6g"}}`})
	if moved, total, err := f.svc.AllocRecalculate(f.ctx, box); err != nil || !moved || total != 2 {
		t.Fatalf("by memory: %v %d %v", moved, total, err)
	}
	// A type never granted here is priced from the estate's newest grant: workspaces at 3g elsewhere.
	f.allocLease(allocLeaseSpec{slot: "WORKSPACE", owner: "qits-workspaces", ownerRef: "w1", state: "RUNNING", target: &f.lab, spec: `{"image":"x","limits":{"memory":"3g"}}`})
	if _, total, err := f.svc.AllocRecalculate(f.ctx, box); err != nil || total != 4 {
		t.Fatalf("the most of either: %d %v", total, err)
	}

	// The settings door refuses a maximum the memory cannot hold, naming what it holds.
	three := 3
	_, err := f.svc.PatchTarget(f.ctx, box, targets.PatchTargetInput{Maximums: map[targets.SlotType]*int{targets.PoolDesk: &three}, HasMaximums: true})
	var se *syserr.Error
	if !allocAsSyserr(err, &se) || se.Status != http.StatusBadRequest || se.Code != syserr.SlotsExceedMemory ||
		se.Message != "target box holds at most 2 desk lease(s) of 6 GiB (14 GiB), not 3" {
		t.Fatalf("refusal %v", err)
	}
	two := 2
	v, err := f.svc.PatchTarget(f.ctx, box, targets.PatchTargetInput{Maximums: map[targets.SlotType]*int{targets.PoolDesk: &two}, HasMaximums: true})
	if err != nil || v.SlotsTotal != 4 || v.Slots.Source.String() != "MEMORY" {
		t.Fatalf("accepted %+v %v", v.SlotsTotal, err)
	}
	f.allocExec("update target set max_desk=3 where id=$1", box)
	if err := f.svc.AllocRequireMemoryHoldsSlots(f.ctx, box); err == nil {
		t.Fatal("the stored maximum of 3 is refused")
	}
}

func allocAsSyserr(err error, se **syserr.Error) bool {
	e, ok := err.(*syserr.Error)
	if ok {
		*se = e
	}
	return ok
}

func TestAllocMaintenanceAsARefusalWordsIt(t *testing.T) {
	f := newOfflineFleet(t)
	if why, err := f.svc.AllocMaintenanceOf(f.ctx, f.lab); err != nil || why != "" {
		t.Fatalf("none: %q %v", why, err)
	}
	now := time.Now().UTC()
	if _, err := f.svc.SetMaintenance(f.ctx, f.lab, nil, nil, allocStr("disk"), nil, allocOps, now); err != nil {
		t.Fatal(err)
	}
	if why, err := f.svc.AllocMaintenanceOf(f.ctx, f.lab); err != nil || why != "target lab is in maintenance until cleared (disk)" {
		t.Fatalf("set: %q %v", why, err)
	}
	if est := f.svc.AllocRequestEstimate(f.ctx); est != 4000 {
		t.Fatalf("no history: the declared figure, %d", est)
	}
}

// TestAllocWhatTheAllocationAnswersWhenTheDatabaseFailsIt breaks one table or column at a time and
// asks each read: it fails, never answering as if nothing were there.
func TestAllocWhatTheAllocationAnswersWhenTheDatabaseFailsIt(t *testing.T) {
	f := newOfflineFleet(t)
	wk := "rel-qits-rr-30"
	f.allocVolume(wk, f.lab, 0)
	f.allocLease(allocLeaseSpec{slot: "WORKSPACE", owner: "qits-workspaces", ownerRef: "q", state: "QUEUED"})
	f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "c1", state: "QUEUED", workKey: &wk, releaseMB: allocI32(0)})

	type read struct {
		name string
		call func() error
	}
	pass := read{"Pass", func() error { _, err := f.svc.Pass(f.ctx); return err }}
	capacity := read{"Capacity", func() error { _, err := f.svc.Capacity(f.ctx, apigen.SlotTypeRelease.String()); return err }}
	estate := read{"EstateOf", func() error { _, err := f.svc.EstateOf(f.ctx, f.lab); return err }}
	takesIts := read{"TakesItsRequest", func() error { _, err := f.svc.AllocTakesItsRequest(f.ctx, admitRelease, wk); return err }}
	takesAnother := read{"TakesAnotherRequest", func() error { _, err := f.svc.AllocTakesAnotherRequest(f.ctx, f.lab); return err }}
	anyRelease := read{"AnyReleaseTarget", func() error { _, err := f.svc.AllocAnyReleaseTarget(f.ctx); return err }}
	waits := read{"WaitsForCapabilities", func() error { _, err := f.svc.AllocWaitsForCapabilities(f.ctx, []string{"kvm"}); return err }}
	volume := read{"VolumeTarget", func() error { _, err := f.svc.AllocVolumeTarget(f.ctx, nil, nil); return err }}
	recalc := read{"Recalculate", func() error { _, _, err := f.svc.AllocRecalculate(f.ctx, f.lab); return err }}
	requireMem := read{"RequireMemoryHoldsSlots", func() error { return f.svc.AllocRequireMemoryHoldsSlots(f.ctx, f.lab) }}
	maint := read{"MaintenanceOf", func() error { _, err := f.svc.AllocMaintenanceOf(f.ctx, f.lab); return err }}
	f.allocExec("update target set memory_total_bytes=$2 where id=$1", f.lab, 64*allocGiB)

	breaks := []struct {
		breakSQL, restoreSQL string
		reads                []read
	}{
		{"alter table lease rename column release_memory_requested_at to rmra_x", "alter table lease rename column rmra_x to release_memory_requested_at", []read{pass, capacity}},
		{"alter table lease rename column granted_at to granted_at_x", "alter table lease rename column granted_at_x to granted_at", []read{pass, capacity, recalc, requireMem, volume}},
		{"alter table target rename to target_x", "alter table target_x rename to target", []read{pass, capacity, takesAnother, anyRelease, waits, volume, estate}},
		{"alter table work_volume rename to work_volume_x", "alter table work_volume_x rename to work_volume", []read{pass, capacity, takesIts, estate}},
		{"alter table lost_work_volume rename to lwv_x", "alter table lwv_x rename to lost_work_volume", []read{estate}},
		{"alter table warm_image rename to warm_image_x", "alter table warm_image_x rename to warm_image", []read{estate}},
		{"alter table target_maintenance_schedule rename to tms_x", "alter table tms_x rename to target_maintenance_schedule", []read{pass, capacity, volume, maint}},
		{"alter table lease rename to lease_x", "alter table lease_x rename to lease", []read{pass, estate}},
		{"alter table lease rename column state to state_x", "alter table lease rename column state_x to state", []read{takesAnother}},
	}
	for _, b := range breaks {
		f.allocExec(b.breakSQL)
		for _, r := range b.reads {
			if err := r.call(); err == nil {
				t.Errorf("%s with %q: no error", r.name, b.breakSQL)
			}
		}
		f.allocExec(b.restoreSQL)
	}
	// Restored, every read answers again.
	for _, r := range []read{pass, capacity, estate, takesIts, takesAnother, anyRelease, waits, volume, recalc, requireMem, maint} {
		if err := r.call(); err != nil {
			t.Errorf("%s after the restore: %v", r.name, err)
		}
	}
	// Without its peaks the request estimate falls back to the declared figure.
	f.allocExec("alter table release_request_peak rename to rrp_x")
	if est := f.svc.AllocRequestEstimate(f.ctx); est != 4000 {
		t.Fatalf("estimate %d", est)
	}
	if !strings.Contains(targets.WorkVolumeName(wk, f.lab), wk) {
		t.Fatal("volume name")
	}
}

// TestAllocATargetViewSaysWhatItsRunnerIsDoing ports the TargetViews reads of a runner's state: an
// upgrade under way, the sign-in commands once a login state arrived, a lease that never started,
// and a target whose maintenance windows cannot be read.
func TestAllocATargetViewSaysWhatItsRunnerIsDoing(t *testing.T) {
	f := newOfflineFleet(t)
	f.allocExec("update target set login_checked_at=now(), credential_volume='qits-cred-lab' where id=$1", f.lab)
	f.reg.MarkLoginSeen(f.lab)
	// Without a workspace image there is no command to run (qits-4813).
	if v, err := f.svc.GetTargetView(f.ctx, f.lab); err != nil || v.LoginCommand != nil || v.KimiLoginCommand != nil || v.AgyLoginCommand != nil {
		t.Fatalf("login commands without a workspace image: %v %v %v %v", v.LoginCommand, v.KimiLoginCommand, v.AgyLoginCommand, err)
	}
	setWarm(t, f.ctx, f.q, "2026.1220.194722")
	v, err := f.svc.GetTargetView(f.ctx, f.lab)
	if err != nil || v.LoginCommand == nil || v.KimiLoginCommand == nil || v.AgyLoginCommand == nil ||
		!strings.Contains(*v.LoginCommand, "qits-cred-lab") || *v.LoginCommand == *v.KimiLoginCommand ||
		!strings.Contains(*v.AgyLoginCommand, "qits-cred-lab:/claude-home") {
		t.Fatalf("login commands %v %v %v %v", v.LoginCommand, v.KimiLoginCommand, v.AgyLoginCommand, err)
	}
	if v.UpgradingFrom != nil || v.UnstartedLease != nil {
		t.Fatalf("nothing under way: %+v", v)
	}

	leaseID := ids.New().String()
	f.allocExec("update target set unstarted_lease_id=$2, unstarted_lease_granted_at=now()-interval '5 minutes', unstarted_lease_at=now() where id=$1", f.lab, leaseID)
	f.reg.MarkDraining(f.conns[f.lab], "2026.1221.90000")
	v, err = f.svc.GetTargetView(f.ctx, f.lab)
	if err != nil || v.UpgradingFrom == nil || *v.UpgradingFrom != "2026.1217.110530" || v.UpgradingSince == nil {
		t.Fatalf("upgrading %v %v %v", v.UpgradingFrom, v.UpgradingSince, err)
	}
	if v.UnstartedLease == nil || v.UnstartedLease.LeaseID != leaseID || v.UnstartedLease.GrantedAt == nil || v.UnstartedLease.SettledAt == nil {
		t.Fatalf("unstarted %+v", v.UnstartedLease)
	}

	row, err := f.q.GetTarget(f.ctx, f.lab2)
	if err != nil {
		t.Fatal(err)
	}
	f.allocExec("alter table target_maintenance_schedule rename to tms_x")
	if v := f.svc.TargetToView(f.ctx, row, nil, nil); v.Name != "lab-2" || v.MaintenanceSchedules == nil || len(v.MaintenanceSchedules) != 0 {
		t.Fatalf("without its windows the view still reads: %+v", v.MaintenanceSchedules)
	}
	f.allocExec("alter table tms_x rename to target_maintenance_schedule")
}
