package targets_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// OfflineTargetsTest, its failures: the sweep of a target offline past the grace, when the database
// refuses one of its steps. A step that fails takes nothing with it that it could not finish: the
// volumes stay held when they could not be lost, and a lease or command it could not end stays live.

type allocOfflineCase struct {
	name         string
	purging      bool
	breakSQL     func(f *offlineFleet)
	restoreSQL   func(f *offlineFleet)
	lost, ended  int
	failedExecs  int
	volumeIsLost bool
}

func TestAllocWhatTheOfflineSweepDoesWhenTheDatabaseFailsAStep(t *testing.T) {
	rename := func(from, to string) func(f *offlineFleet) {
		return func(f *offlineFleet) { f.allocExec("alter table " + from + " rename to " + to) }
	}
	cases := []allocOfflineCase{
		{name: "the targets cannot be read", breakSQL: rename("target", "target_x"), restoreSQL: rename("target_x", "target")},
		{name: "the volumes cannot be read", breakSQL: rename("work_volume", "work_volume_x"), restoreSQL: rename("work_volume_x", "work_volume")},
		{name: "no lost row can be written", breakSQL: rename("lost_work_volume", "lwv_x"), restoreSQL: rename("lwv_x", "lost_work_volume")},
		{
			name:       "the volume cannot be marked lost",
			breakSQL:   func(f *offlineFleet) { f.allocRefuse("work_volume", "update") },
			restoreSQL: func(f *offlineFleet) { f.allocAllow("work_volume") },
		},
		{
			name: "a purging volume cannot be deleted", purging: true,
			breakSQL:   func(f *offlineFleet) { f.allocRefuse("work_volume", "delete") },
			restoreSQL: func(f *offlineFleet) { f.allocAllow("work_volume") },
		},
		{
			name:       "the lease cannot be ended",
			breakSQL:   func(f *offlineFleet) { f.allocRefuse("lease", "update") },
			restoreSQL: func(f *offlineFleet) { f.allocAllow("lease") },
			lost:       1, ended: 0, failedExecs: 1, volumeIsLost: true,
		},
		{
			name:       "the command cannot be failed",
			breakSQL:   func(f *offlineFleet) { f.allocRefuse("lease_exec", "update") },
			restoreSQL: func(f *offlineFleet) { f.allocAllow("lease_exec") },
			lost:       1, ended: 1, failedExecs: 0, volumeIsLost: true,
		},
		{
			name: "the commands cannot be read", breakSQL: rename("lease_exec", "lease_exec_x"), restoreSQL: rename("lease_exec_x", "lease_exec"),
			lost: 1, ended: 1, failedExecs: 0, volumeIsLost: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newOfflineFleet(t)
			wk := "rel-qits-rr-40"
			f.allocVolume(wk, f.lab, 0)
			if c.purging {
				f.allocExec("update work_volume set purge_requested_at=now() where work_key=$1", wk)
			}
			id := f.allocLease(allocLeaseSpec{slot: "RELEASE", owner: admitRelease, ownerRef: "c1", state: "RUNNING", target: &f.lab, workKey: &wk, releaseMB: allocI32(0)})
			exec := f.command(id, wk)
			since := f.drop(f.lab)

			c.breakSQL(f)
			swept := f.svc.OfflineTargetsTick(f.ctx, since.Add(offlineGrace+time.Second))
			c.restoreSQL(f)

			if len(swept.Lost) != c.lost || len(swept.Ended) != c.ended || len(swept.FailedExecs) != c.failedExecs {
				t.Fatalf("swept %d lost, %d ended, %d commands failed; want %d, %d, %d",
					len(swept.Lost), len(swept.Ended), len(swept.FailedExecs), c.lost, c.ended, c.failedExecs)
			}
			if c.lost == 0 && !swept.Empty() {
				t.Fatal("an empty sweep says so")
			}
			v, err := f.q.GetWorkVolume(f.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: wk})
			if c.volumeIsLost != (err == nil && v.LostAt != nil) {
				t.Fatalf("volume lost: want %v, got %+v %v", c.volumeIsLost, v.LostAt, err)
			}
			if wantEnded := c.ended == 1; (f.leaseRow(id).State == apigen.ListLeasesStateEnded.String()) != wantEnded {
				t.Fatalf("lease %s, want ended=%v", f.leaseRow(id).State, wantEnded)
			}
			if wantFailed := c.failedExecs == 1; (f.execRow(exec).State == "FAILED") != wantFailed {
				t.Fatalf("command %s, want failed=%v", f.execRow(exec).State, wantFailed)
			}
		})
	}
}
