package targets_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// A lease that is ended, resized or given a new spec while another writer is between its read and
// its write keeps that change (qits-5159). The writer is stopped there by a lock the test holds.

// raceLockPass stops a pass after it read the leases: the schedules are read next.
const raceLockPass = "lock table target_maintenance_schedule in access exclusive mode"

// raceLockLease stops a writer at the row of one lease.
const raceLockLease = "select 1 from lease where id=$1 for update"

// raceNewRig is a lease rig without the background passes, so that every pass is the test's own,
// and with a deadline on all it does: a failing test must not hang.
func raceNewRig(t *testing.T) *leaseRig {
	t.Helper()
	r := leaseNewRig(t, nil, nil)
	r.svc.Close()
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	t.Cleanup(cancel)
	r.ctx = ctx
	return r
}

// during runs change while write waits for the lock that lock takes, then lets write finish. The
// events and frames recorded afterwards are those of write alone.
func (r *leaseRig) during(write, change func(), lock string, args ...any) {
	r.t.Helper()
	tx, err := r.pool.Begin(r.ctx)
	if err != nil {
		r.t.Fatalf("begin: %v", err)
	}
	// A transaction left open would make the pool's Close wait for ever.
	r.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(r.ctx, lock, args...); err != nil {
		r.t.Fatalf("%s: %v", lock, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		write()
	}()
	leaseEventually(r.t, "the writer to wait for the lock", func() bool {
		var n int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'`).Scan(&n); err != nil {
			r.t.Fatalf("read the waiting statements: %v", err)
		}
		return n > 0
	})
	change()
	r.outbox.reset()
	for _, s := range r.senders {
		s.clear()
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatalf("release the lock: %v", err)
	}
	select {
	case <-done:
	case <-r.ctx.Done():
		r.t.Fatal("the writer did not finish")
	}
}

// passDuring runs change between the read and the writes of a pass and answers its decisions.
func (r *leaseRig) passDuring(change func()) []targets.AllocDecision {
	r.t.Helper()
	var decisions []targets.AllocDecision
	var err error
	r.during(func() { decisions, err = r.svc.Pass(r.ctx) }, change, raceLockPass)
	if err != nil {
		r.t.Fatalf("pass: %v", err)
	}
	return decisions
}

// endAs ends the lease as its owner and wants the answered state.
func (r *leaseRig) endAs(id, owner, want string) {
	r.t.Helper()
	v, err := r.svc.EndLeaseByOwner(r.ctx, id, owner, "")
	if err != nil || string(v.State) != want {
		r.t.Fatalf("end = %s, %v, want %s", v.State, err, want)
	}
}

// changedLeases are the ids of the leases a TargetLeaseChanged was published for.
func (r *leaseRig) changedLeases() []string {
	var out []string
	for _, e := range r.outbox.named("TargetLeaseChanged") {
		id, _ := e.payload["leaseId"].(string)
		out = append(out, id)
	}
	return out
}

func (r *leaseRig) wantSkipped(id string, decisions []targets.AllocDecision) {
	r.t.Helper()
	if slices.ContainsFunc(decisions, func(d targets.AllocDecision) bool { return d.LeaseID == id }) {
		r.t.Errorf("the pass answered a decision for the changed lease: %+v", decisions)
	}
	if slices.Contains(r.changedLeases(), id) {
		r.t.Error("the pass published a TargetLeaseChanged for the changed lease")
	}
}

// releaseTarget is a connected target that takes RELEASE leases.
func (r *leaseRig) releaseTarget(name string) (string, *leaseSender) {
	r.t.Helper()
	id := r.target(name, 8000)
	s := r.connect(id)
	r.exec(`update target set capabilities='{"releaseIsolation":true,"projectSessions":true}' where id=$1`, id)
	return id, s
}

func TestRaceALeaseEndedDuringItsGrantStaysEndedAndTheOthersAreGranted(t *testing.T) {
	r := raceNewRig(t)
	lab, labSender := r.releaseTarget("lab")
	lab2, lab2Sender := r.releaseTarget("lab-2")
	endedKey, otherKey := "rel-rr-1", "rel-rr-2"
	ended := r.lease("RELEASE", leaseRelease, "rel-1", &endedKey, nil, "QUEUED")
	other := r.lease("RELEASE", leaseRelease, "rel-2", &otherKey, nil, "QUEUED")
	r.exec("update lease set pin_target_id=$2 where id=$1", ended, lab)
	r.exec("update lease set pin_target_id=$2 where id=$1", other, lab2)

	decisions := r.passDuring(func() { r.endAs(ended, leaseRelease, "ENDED") })

	if l := r.leaseRow(ended); l.State != "ENDED" || l.TargetID != nil || l.GrantedAt != nil {
		t.Errorf("the ended lease is %s on %v", l.State, l.TargetID)
	}
	r.wantSkipped(ended, decisions)
	if _, err := r.q.GetWorkVolume(r.ctx, store.GetWorkVolumeParams{OwnerApp: leaseRelease, WorkKey: endedKey}); err == nil {
		t.Error("the pass made a work volume for the ended lease")
	}
	if n := len(labSender.typed(protocol.TypeEstate)); n != 0 {
		t.Errorf("the pass pushed %d estates to the target of the ended lease", n)
	}

	if l := r.leaseRow(other); l.State != "GRANTED" || l.TargetID == nil || *l.TargetID != lab2 {
		t.Errorf("the other lease is %s on %v, want it granted", l.State, l.TargetID)
	}
	if len(decisions) != 1 || decisions[0].LeaseID != other || !decisions[0].Granted() {
		t.Errorf("decisions = %+v, want the other lease's grant alone", decisions)
	}
	if got := r.changedLeases(); !slices.Equal(got, []string{other}) {
		t.Errorf("published changes of %v, want %s", got, other)
	}
	if _, err := r.q.GetWorkVolume(r.ctx, store.GetWorkVolumeParams{OwnerApp: leaseRelease, WorkKey: otherKey}); err != nil {
		t.Errorf("the other lease's work volume: %v", err)
	}
	if len(lab2Sender.typed(protocol.TypeEstate)) == 0 {
		t.Error("no estate was pushed to the target of the other lease")
	}
}

// Writing why a lease waits is enough to bring an ended one back.
func TestRaceALeaseEndedWhileItCannotBePlacedStaysEnded(t *testing.T) {
	r := raceNewRig(t)
	r.connect(r.target("lab", 0)) // not signed in, so it takes no WORKSPACE lease
	id := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, nil, "QUEUED")

	decisions := r.passDuring(func() { r.endAs(id, "qits-workspaces", "ENDED") })

	if l := r.leaseRow(id); l.State != "ENDED" || l.EndedAt == nil || l.Detail != nil {
		t.Errorf("the ended lease is %s, ended at %v, detail %v", l.State, l.EndedAt, l.Detail)
	}
	r.wantSkipped(id, decisions)

	// Unchanged, such a lease is told why it waits and its decision is answered.
	waits := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, nil, "QUEUED")
	decisions, err := r.svc.Pass(r.ctx)
	if err != nil || len(decisions) != 1 || decisions[0].LeaseID != waits || decisions[0].Granted() {
		t.Fatalf("decisions = %+v, %v, want the waiting lease's", decisions, err)
	}
	if l := r.leaseRow(waits); l.State != "QUEUED" || l.Detail == nil || *l.Detail != decisions[0].Detail {
		t.Errorf("the waiting lease is %s with detail %v", l.State, l.Detail)
	}
}

func TestRaceALeaseEndedDuringItsGrowthStaysEnding(t *testing.T) {
	for _, c := range []struct {
		name  string
		other int // MB of release memory that another lease holds
	}{
		{"the growth is granted", 0},
		{"the growth has to wait", 7000},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := raceNewRig(t)
			lab, sender := r.releaseTarget("lab")
			key := "rel-rr-1"
			if _, err := r.q.CreateWorkVolume(r.ctx, store.CreateWorkVolumeParams{
				OwnerApp: leaseRelease, WorkKey: key, TargetID: lab, VolumeName: "vol-1", CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("create volume: %v", err)
			}
			if c.other > 0 {
				busy := r.lease("RELEASE", leaseRelease, "rel-2", nil, &lab, "RUNNING")
				r.exec("update lease set release_memory=$2 where id=$1", busy, c.other)
			}
			id := r.lease("RELEASE", leaseRelease, "rel-1", &key, &lab, "RUNNING")
			r.exec("update lease set release_memory=500, release_memory_requested=2000, release_memory_requested_at=now() where id=$1", id)

			decisions := r.passDuring(func() { r.endAs(id, leaseRelease, "ENDING") })

			l := r.leaseRow(id)
			if l.State != "ENDING" || l.EndingSince == nil || l.Detail != nil {
				t.Errorf("the ended lease is %s since %v, detail %v", l.State, l.EndingSince, l.Detail)
			}
			if *l.ReleaseMemory != 500 || l.MemoryGeneration != 0 {
				t.Errorf("the ended lease grew to %d MB, generation %d", *l.ReleaseMemory, l.MemoryGeneration)
			}
			r.wantSkipped(id, decisions)
			if n := len(sender.typed(protocol.TypeEstate)); n != 0 {
				t.Errorf("the pass pushed %d estates", n)
			}
			v, err := r.q.GetWorkVolume(r.ctx, store.GetWorkVolumeParams{OwnerApp: leaseRelease, WorkKey: key})
			if err != nil || v.PeakReleaseMemory != 0 {
				t.Errorf("recorded peak = %d, %v, want none", v.PeakReleaseMemory, err)
			}
		})
	}
}

// The decision was made for the old spec and size: the lease waits for the next pass, which grants
// it with the new ones.
func TestRaceAQueuedLeaseChangedDuringAPassKeepsTheChange(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *leaseRig, id string) error
		mb     int32
	}{
		{"a new spec", func(r *leaseRig, id string) error {
			spec := leaseSpec()
			spec["env"] = map[string]any{"STEP": "2"}
			_, err := r.svc.ReplaceLeaseSpec(r.ctx, id, leaseRelease, spec)
			return err
		}, 1000},
		{"a new size", func(r *leaseRig, id string) error {
			mb := 2000
			_, err := r.svc.ResizeLease(r.ctx, id, leaseRelease, &mb)
			return err
		}, 2000},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := raceNewRig(t)
			r.releaseTarget("lab")
			id := r.lease("RELEASE", leaseRelease, "rel-1", nil, nil, "QUEUED")
			before := r.leaseRow(id)

			var changed store.Lease
			decisions := r.passDuring(func() {
				if err := c.change(r, id); err != nil {
					t.Fatalf("change: %v", err)
				}
				changed = r.leaseRow(id)
			})
			if *changed.SpecHash == *before.SpecHash {
				t.Fatal("the change left the spec as it was")
			}

			keeps := func(when, state string) {
				t.Helper()
				l := r.leaseRow(id)
				if l.State != state || *l.SpecHash != *changed.SpecHash || string(l.Spec) != string(changed.Spec) || *l.ReleaseMemory != c.mb {
					t.Errorf("%s the lease is %s with %d MB and spec %s, want %s with %d MB and %s",
						when, l.State, *l.ReleaseMemory, l.Spec, state, c.mb, changed.Spec)
				}
			}
			keeps("after the pass", "QUEUED")
			r.wantSkipped(id, decisions)
			if _, err := r.svc.Pass(r.ctx); err != nil {
				t.Fatalf("next pass: %v", err)
			}
			keeps("after the next pass", "GRANTED")
		})
	}
}

// A write that fails is no changed lease: the pass answers the error.
func TestRaceAPassAnswersAFailedWrite(t *testing.T) {
	for _, c := range []struct {
		name string
		make func(r *leaseRig)
	}{
		{"of a grant", func(r *leaseRig) {
			r.lease("RELEASE", leaseRelease, "rel-1", nil, nil, "QUEUED")
		}},
		{"of why a lease waits", func(r *leaseRig) {
			r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, nil, "QUEUED")
		}},
		{"of a growth", func(r *leaseRig) {
			lab := r.target("lab-2", 8000)
			r.connect(lab)
			id := r.lease("RELEASE", leaseRelease, "rel-1", nil, &lab, "RUNNING")
			r.exec("update lease set release_memory_requested=2000, release_memory_requested_at=now() where id=$1", id)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := raceNewRig(t)
			r.releaseTarget("lab")
			c.make(r)
			r.exec(`create function refuse_write() returns trigger language plpgsql as $$ begin raise exception 'refused by the test'; end $$`)
			r.exec("create trigger refuse_write before update on lease for each row execute function refuse_write()")
			if _, err := r.svc.Pass(r.ctx); err == nil || !strings.Contains(err.Error(), "refused by the test") {
				t.Fatalf("pass = %v, want the error of the write", err)
			}
		})
	}
}

func TestRaceALeaseEndedDuringAnInventoryStaysEnding(t *testing.T) {
	r := raceNewRig(t)
	lab := r.target("lab", 0)
	r.connect(lab)
	first := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")
	second := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "RUNNING")
	r.exec("update lease set requested_at=now()-interval '1 hour' where id=$1", first)

	kills := int64(3)
	r.during(func() {
		r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Leases: []protocol.LeaseReport{
			{LeaseID: first, State: "RUNNING", OomKills: &kills}, {LeaseID: second, State: "RUNNING", OomKills: &kills},
		}})
	}, func() { r.endAs(second, "qits-workspaces", "ENDING") }, raceLockLease, first)

	if l := r.leaseRow(second); l.State != "ENDING" || l.EndingSince == nil {
		t.Errorf("the ended lease is %s since %v, want ENDING", l.State, l.EndingSince)
	}
	// The report is applied all the same.
	for _, id := range []string{first, second} {
		if l := r.leaseRow(id); l.OomKills == nil || *l.OomKills != kills {
			t.Errorf("OOM kills of %s = %v, want %d", l.OwnerRef, l.OomKills, kills)
		}
	}
}

func TestRaceAPreparerEndedDuringItsNewSpecStaysEnded(t *testing.T) {
	for _, c := range []struct {
		name, state, ended string
	}{
		// Its target gets a new preparer at once.
		{"queued", "QUEUED", "ENDED"},
		// Its target gets a new one when its container is gone.
		{"running", "RUNNING", "ENDING"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := raceNewRig(t)
			r.releaseTarget("lab")
			r.releaseTarget("lab-2")
			if _, err := r.svc.PutReleasePreparer(r.ctx, leaseRelease, leaseSpec()); err != nil {
				t.Fatalf("put: %v", err)
			}
			if c.state == "RUNNING" {
				r.exec("update lease set state='RUNNING', target_id=pin_target_id, granted_at=now(), started_at=now()")
			}
			rows, err := r.q.ListPreparerLeases(r.ctx)
			if err != nil || len(rows) != 2 {
				t.Fatalf("preparers = %+v, %v, want 2", rows, err)
			}
			first, second := rows[0], rows[1]

			spec := leaseSpec()
			spec["env"] = map[string]any{"STEP": "2"}
			var put targets.ReleasePreparerView
			r.during(func() { put, err = r.svc.PutReleasePreparer(r.ctx, leaseRelease, spec) },
				func() { r.endAs(second.ID, leaseRelease, c.ended) }, raceLockLease, first.ID)
			if err != nil {
				t.Fatalf("put again: %v", err)
			}

			if l := r.leaseRow(second.ID); l.State != c.ended || *l.SpecHash != *second.SpecHash {
				t.Errorf("the ended preparer is %s with spec %s, want %s with its old one", l.State, l.Spec, c.ended)
			}
			if l := r.leaseRow(first.ID); l.State != c.state || *l.SpecHash != *put.SpecHash {
				t.Errorf("the other preparer is %s with spec %s, want %s with the new one", l.State, l.Spec, c.state)
			}
			live := 0
			for _, l := range put.Leases {
				if *r.leaseRow(l.ID).PinTargetID != *second.PinTargetID {
					continue
				}
				live++
				if fresh := l.ID != second.ID; fresh != (c.ended == "ENDED") {
					t.Errorf("the preparer of the ended one's target is %s, %s", l.ID, l.State)
				}
			}
			if live != 1 {
				t.Errorf("%d preparers for the ended one's target, want 1", live)
			}
		})
	}
}
