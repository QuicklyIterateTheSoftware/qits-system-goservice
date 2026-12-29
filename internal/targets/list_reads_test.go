package targets_test

import (
	"fmt"
	"reflect"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// busy gives targetID a signed-in runner, a maintenance window, and n running release leases, each
// with its volume.
func (f *offlineFleet) busy(targetID, name string, n int) {
	f.t.Helper()
	f.allocExec("update target set login_checked_at=now(), credential_volume='qits-cred-'||name where id=$1", targetID)
	f.reg.MarkLoginSeen(targetID)
	f.allocExec(`insert into target_maintenance_schedule (id, target_id, days, start_time, end_time, zone, reason, created_by, created_at)
		values (gen_random_uuid(), $1, '', '03:00', '04:00', 'UTC', $2, 'suite', now())`, targetID, "window of "+name)
	for i := range n {
		key := "rel-" + name + "-" + string(rune('a'+i))
		f.allocVolume(key, targetID, int32(1000*i))
		f.lease("RELEASE", admitRelease, key, &key, &targetID, nil, "RUNNING")
	}
}

// Listing many targets asks the database as often as listing one (qits-5595), and says of each
// target what the read of that target alone says.
func TestListingTargetsAsksTheDatabaseOnceForAll(t *testing.T) {
	f := newOfflineFleet(t)
	setWarm(t, f.ctx, f.q, "2026.1220.194722")
	f.allocExec("delete from target where id=$1", f.lab2)
	f.busy(f.lab, "lab", 1)
	f.lease("RELEASE", admitRelease, "waiting", ptrStr("rel-waiting"), nil, nil, "QUEUED")

	asked := f.svc.CountQueries()
	count := func(want int) (list, usage int64) {
		t.Helper()
		asked.Store(0)
		rows, err := f.svc.ListTargets(f.ctx)
		if err != nil || len(rows) != want {
			t.Fatalf("%d targets, want %d: %v", len(rows), want, err)
		}
		list = asked.Swap(0)
		if _, err := f.svc.TargetsUsage(f.ctx); err != nil {
			t.Fatal(err)
		}
		return list, asked.Load()
	}
	oneList, oneUsage := count(1)
	if oneList == 0 || oneUsage == 0 {
		t.Fatalf("counted %d and %d queries", oneList, oneUsage)
	}
	for i, name := range []string{"lab-b", "lab-c"} {
		f.busy(f.target(name, 16000), name, i+2)
	}
	f.busy(f.target("lab-none", 0), "lab-none", 0) // offers no release memory
	if list, usage := count(4); list != oneList || usage != oneUsage {
		t.Errorf("4 targets: %d queries for the list and %d for the usage, 1 target: %d and %d", list, usage, oneList, oneUsage)
	}

	rows, err := f.svc.ListTargets(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := f.svc.TargetsUsage(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	inUsage := map[string]*targets.TargetReleaseMemoryView{}
	for _, u := range usage.Targets {
		inUsage[u.Name] = u.ReleaseMemory
	}
	held := map[string]int32{"lab": 1, "lab-b": 2, "lab-c": 3}
	for _, row := range rows {
		alone, err := f.svc.GetTargetView(f.ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(row, alone) {
			t.Errorf("%s in the list: %+v\nalone: %+v", row.Name, row, alone)
		}
		if !reflect.DeepEqual(inUsage[row.Name], row.ReleaseMemory) {
			t.Errorf("%s in the usage: %+v, in the list: %+v", row.Name, inUsage[row.Name], row.ReleaseMemory)
		}
		if row.LoginCommand == nil || len(row.MaintenanceSchedules) != 1 || *row.MaintenanceSchedules[0].Reason != "window of "+row.Name {
			t.Errorf("%s: login %v, windows %+v", row.Name, row.LoginCommand, row.MaintenanceSchedules)
		}
		switch m := row.ReleaseMemory; {
		case row.Name == "lab-none":
			if m != nil {
				t.Errorf("lab-none offers %+v", m)
			}
		case m == nil || m.Provisioned != held[row.Name] || m.Used == 0 || m.Queued != 1:
			t.Errorf("%s: %+v", row.Name, m)
		}
	}
}

// The capacity read takes both kinds of charges from one scan of the leases (qits-5595): the same as
// the two queries say apart, also for a tie, a gone target and a lease that names no memory.
func TestTheChargesOfOneScanAreThoseOfTheTwoQueries(t *testing.T) {
	f := newOfflineFleet(t)
	same := func(name string, pools int) {
		t.Helper()
		apart, together, err := f.svc.Charges(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n := reflect.ValueOf(apart[1]).Len(); n != pools || !reflect.DeepEqual(apart, together) {
			t.Errorf("%s, want %d pools: apart %v, together %v", name, pools, apart, together)
		}
	}
	same("no lease", 0)
	n := 0
	lease := func(target *string, slot string, reserved bool, second int, spec string) {
		n++
		id := f.lease(slot, "suite", fmt.Sprint(n), nil, target, nil, "ENDED")
		f.allocExec("update lease set granted_at=timestamptz '2026-06-01 12:00:00Z' + make_interval(secs => $2), reserved=$3, spec=$4::jsonb where id=$1", id, second, reserved, spec)
	}
	memory := func() string { return fmt.Sprintf(`{"limits":{"memory":"%dm"}}`, 100+n) }
	lease(&f.lab, "WORKSPACE", false, 1, memory())
	same("one lease", 1)
	for i := range 60 {
		lease([]*string{&f.lab, &f.lab2, nil}[i%3], []string{"RELEASE", "WORKSPACE", "WORKSPACE", "IMAGE_BUILD"}[i%4], i%4 == 2, 2+i/24, memory())
	}
	same("ties and gone targets", 4)
	lease(nil, "WORKSPACE", false, 100, memory())
	same("the newest has no target", 4)
	lease(&f.lab, "RELEASE", false, 101, `{}`)
	same("the newest names no memory", 3)
}
