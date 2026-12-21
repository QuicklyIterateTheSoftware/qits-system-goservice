package store_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func clock(h, m int64) pgtype.Time {
	return pgtype.Time{Microseconds: (h*60 + m) * 60 * 1_000_000, Valid: true}
}

func TestQueriesTargetMaintenanceWindow(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")

	set, err := q.SetTargetMaintenance(ctx, store.SetTargetMaintenanceParams{
		ID: tgt.ID, MaintenanceStartsAt: ptr(at(10)), MaintenanceUntil: ptr(at(70)),
		MaintenanceReason: ptr("kernel"), MaintenanceLeases: ptr("DRAIN"), MaintenanceSetBy: ptr("alice"),
		MaintenanceSetAt: ptr(at(1)),
	})
	must(t, err)
	timeEq(t, "starts", set.MaintenanceStartsAt, at(10))
	timeEq(t, "until", set.MaintenanceUntil, at(70))
	ptrEq(t, "reason", set.MaintenanceReason, "kernel")
	ptrEq(t, "leases", set.MaintenanceLeases, "DRAIN")
	ptrEq(t, "set by", set.MaintenanceSetBy, "alice")

	must(t, q.UpdateTargetMaintenanceLeasesEndedAt(ctx, store.UpdateTargetMaintenanceLeasesEndedAtParams{ID: tgt.ID, MaintenanceLeasesEndedAt: ptr(at(11))}))
	must(t, q.UpdateTargetMaintenanceAnnouncedAt(ctx, store.UpdateTargetMaintenanceAnnouncedAtParams{ID: tgt.ID, MaintenanceAnnouncedAt: ptr(at(5))}))
	got, err := q.GetTarget(ctx, tgt.ID)
	must(t, err)
	timeEq(t, "leases ended", got.MaintenanceLeasesEndedAt, at(11))
	timeEq(t, "announced", got.MaintenanceAnnouncedAt, at(5))

	// Setting a window again resets the ended marker.
	set, err = q.SetTargetMaintenance(ctx, store.SetTargetMaintenanceParams{ID: tgt.ID, MaintenanceStartsAt: ptr(at(20))})
	must(t, err)
	isNil(t, "ended reset", set.MaintenanceLeasesEndedAt)
	isNil(t, "reason nil", set.MaintenanceReason)

	must(t, q.ClearTargetMaintenance(ctx, tgt.ID))
	got, err = q.GetTarget(ctx, tgt.ID)
	must(t, err)
	isNil(t, "starts cleared", got.MaintenanceStartsAt)
	isNil(t, "until cleared", got.MaintenanceUntil)
	isNil(t, "set by cleared", got.MaintenanceSetBy)
	timeEq(t, "announced kept", got.MaintenanceAnnouncedAt, at(5))

	_, err = q.SetTargetMaintenance(ctx, store.SetTargetMaintenanceParams{ID: newID()})
	mustNoRows(t, err)
}

func TestQueriesMaintenanceSchedules(t *testing.T) {
	q, ctx := openQ(t)
	t1 := mkTarget(t, ctx, q, "b-node")
	t2 := mkTarget(t, ctx, q, "a-node")

	ids2, err := q.ListTargetIDs(ctx)
	must(t, err)
	sameSeq(t, "target ids by name", ids2, []string{t2.ID, t1.ID})

	mk := func(target string, minute int, reason *string) store.TargetMaintenanceSchedule {
		s, err := q.CreateMaintenanceSchedule(ctx, store.CreateMaintenanceScheduleParams{
			ID: newID(), TargetID: target, Days: "MON,TUE", StartTime: clock(2, 30), EndTime: clock(4, 0),
			Zone: "Europe/Berlin", Reason: reason, CreatedBy: "alice", CreatedAt: at(minute),
		})
		must(t, err)
		return s
	}
	s1 := mk(t1.ID, 1, ptr("patching"))
	s2 := mk(t2.ID, 2, nil)
	s3 := mk(t1.ID, 3, nil)
	eq(t, "days", s1.Days, "MON,TUE")
	eq(t, "start", s1.StartTime, clock(2, 30))
	eq(t, "end", s1.EndTime, clock(4, 0))
	ptrEq(t, "reason", s1.Reason, "patching")
	isNil(t, "reason nil", s2.Reason)

	got, err := q.GetMaintenanceSchedule(ctx, s1.ID)
	must(t, err)
	eq(t, "zone", got.Zone, "Europe/Berlin")
	_, err = q.GetMaintenanceSchedule(ctx, newID())
	mustNoRows(t, err)

	sch := func(r []store.TargetMaintenanceSchedule) []string {
		return ids(r, func(s store.TargetMaintenanceSchedule) string { return s.ID })
	}
	all, err := q.ListMaintenanceSchedules(ctx)
	must(t, err)
	sameSeq(t, "all", sch(all), []string{s1.ID, s2.ID, s3.ID})
	mine, err := q.ListMaintenanceSchedulesByTarget(ctx, t1.ID)
	must(t, err)
	sameSeq(t, "by target", sch(mine), []string{s1.ID, s3.ID})
	n, err := q.CountMaintenanceSchedulesByTarget(ctx, t1.ID)
	must(t, err)
	eq(t, "count", n, int64(2))

	must(t, q.DeleteMaintenanceSchedule(ctx, s1.ID))
	n, err = q.CountMaintenanceSchedulesByTarget(ctx, t1.ID)
	must(t, err)
	eq(t, "count after delete", n, int64(1))
}

func TestQueriesListLeasesToEndForMaintenance(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")
	other := mkTarget(t, ctx, q, "n2")
	granted := mkLease(t, ctx, q, leaseOpts{state: "GRANTED", target: tgt.ID})
	running := mkLease(t, ctx, q, leaseOpts{state: "RUNNING", target: tgt.ID})
	mkLease(t, ctx, q, leaseOpts{state: "RUNNING", target: tgt.ID, slot: "RELEASE", role: "PREPARER"})
	mkLease(t, ctx, q, leaseOpts{state: "ENDING", target: tgt.ID})
	mkLease(t, ctx, q, leaseOpts{state: "RUNNING", target: other.ID})

	got, err := q.ListLeasesToEndForMaintenance(ctx, &tgt.ID)
	must(t, err)
	want := []string{granted.ID, running.ID}
	if granted.ID > running.ID {
		want = []string{running.ID, granted.ID}
	}
	sameSeq(t, "to end", got, want)
}
