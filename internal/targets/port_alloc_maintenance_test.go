package targets_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The maintenance doors and the sweep (qits-3705), against the database: a window is set, cleared,
// scheduled and removed, each audited; the sweep announces a start and an end exactly once, ends an
// END window's leases once, and clears an ad hoc window whose time is up.

var allocOps = targets.Operator{Actor: "ops@qits", Roles: "qits:admin"}

func allocStr(s string) *string { return &s }

func allocWantErr(t *testing.T, err error, status int, contains string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != status || !strings.Contains(se.Message, contains) {
		t.Fatalf("error %v, want %d containing %q", err, status, contains)
	}
}

func (f *offlineFleet) allocEvents(name string) []map[string]any {
	f.outbox.mu.Lock()
	defer f.outbox.mu.Unlock()
	var out []map[string]any
	for _, e := range f.outbox.events {
		if e.name == name {
			out = append(out, e.payload)
		}
	}
	return out
}

func (f *offlineFleet) allocAudit(targetID, op string) []targets.TargetAuditView {
	var out []targets.TargetAuditView
	for _, r := range f.audit(targetID) {
		if r.Operation == op {
			out = append(out, r)
		}
	}
	return out
}

func TestAllocMaintenanceRequireTargetID(t *testing.T) {
	if targets.RequireTargetID(ids.New().String()) != nil {
		t.Fatal("a UUID is a target id")
	}
	allocWantErr(t, targets.RequireTargetID("lab"), http.StatusNotFound, "No target lab")
}

func TestAllocMaintenanceAnAdHocWindowIsSetAnnouncedAndCleared(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	until := now.Add(2 * time.Hour)
	v, err := f.svc.SetMaintenance(f.ctx, f.lab, nil, &until, allocStr("  kernel update  "), nil, allocOps, now)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if !v.Maintenance.Active || v.Maintenance.Kind.String() != "AD_HOC" || *v.Maintenance.Reason != "kernel update" || v.Maintenance.Leases.String() != apigen.TargetMaintenanceLeasesDrain.String() {
		t.Fatalf("maintenance %+v", v.Maintenance)
	}
	if v.MaintenanceWindow == nil || !v.MaintenanceWindow.Active || *v.MaintenanceWindow.SetBy != allocOps.Actor {
		t.Fatalf("window %+v", v.MaintenanceWindow)
	}
	started := f.allocEvents("TargetMaintenanceStarted")
	if len(started) != 1 || started[0]["targetId"] != f.lab || started[0]["startedBy"] != allocOps.Actor {
		t.Fatalf("started %v", started)
	}
	set := f.allocAudit(f.lab, targets.AuditMaintenanceSet)
	if len(set) != 1 || set[0].Outcome != "SET" || !strings.Contains(*set[0].Detail, "leases DRAIN") {
		t.Fatalf("audit %+v", set)
	}

	// The tick finds nothing more to announce.
	if moved := f.svc.MaintenanceTick(f.ctx, time.Now().UTC()); len(moved) != 0 {
		t.Fatalf("moved %v", moved)
	}
	// A lease waits, and says why.
	c, err := f.svc.Capacity(f.ctx, apigen.SlotTypeRelease.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range c.Targets {
		if e.Name == "lab" && (e.Detail == nil || !strings.HasPrefix(*e.Detail, "target lab is in maintenance until ")) {
			t.Fatalf("capacity of lab %+v", e)
		}
	}

	v, err = f.svc.ClearMaintenance(f.ctx, f.lab, allocOps, time.Now().UTC())
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if v.Maintenance.Active || v.MaintenanceWindow != nil {
		t.Fatalf("after clear %+v %+v", v.Maintenance, v.MaintenanceWindow)
	}
	ended := f.allocEvents("TargetMaintenanceEnded")
	if len(ended) != 1 || ended[0]["endedBy"] != allocOps.Actor {
		t.Fatalf("ended %v", ended)
	}
	cleared := f.allocAudit(f.lab, targets.AuditMaintenanceClear)
	if len(cleared) != 1 || cleared[0].Outcome != "CLEARED" {
		t.Fatalf("clear audit %+v", cleared)
	}
	// Clearing again is a no-op, still audited, announcing nothing.
	if _, err := f.svc.ClearMaintenance(f.ctx, f.lab, allocOps, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if n := len(f.allocAudit(f.lab, targets.AuditMaintenanceClear)); n != 2 || len(f.allocEvents("TargetMaintenanceEnded")) != 1 {
		t.Fatalf("a second clear: %d audits, %d ends", n, len(f.allocEvents("TargetMaintenanceEnded")))
	}
	if last := f.allocAudit(f.lab, targets.AuditMaintenanceClear); last[0].Outcome != "NOOP" && last[1].Outcome != "NOOP" {
		t.Fatalf("a second clear is NOOP: %+v", last)
	}
}

func TestAllocMaintenanceAWindowThatStartsLaterIsAnnouncedWhenItStartsAndClearedWhenItEnds(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	from, until := now.Add(time.Hour), now.Add(2*time.Hour)
	v, err := f.svc.SetMaintenance(f.ctx, f.lab, &from, &until, nil, allocStr("end"), allocOps, now)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if v.Maintenance.Active || v.MaintenanceWindow == nil || v.MaintenanceWindow.Active || v.MaintenanceWindow.Leases.String() != apigen.TargetMaintenanceLeasesEnd.String() {
		t.Fatalf("a later window is set, not active: %+v %+v", v.Maintenance, v.MaintenanceWindow)
	}
	running := f.lease("WORKSPACE", "qits-workspaces", "qits", nil, &f.lab, nil, "RUNNING")
	preparer := f.lease("RELEASE", admitRelease, "prep", nil, &f.lab, allocStr("PREPARER"), "RUNNING")
	if len(f.allocEvents("TargetMaintenanceStarted")) != 0 {
		t.Fatal("nothing started yet")
	}
	// The clock reaches the start: announced once, its END leases ended once, by its setter.
	moved := f.svc.MaintenanceTick(f.ctx, from.Add(time.Minute))
	if len(moved) != 1 || moved[0] != f.lab {
		t.Fatalf("moved %v", moved)
	}
	if got := f.leaseRow(running); got.State != "ENDED" && got.State != "ENDING" {
		t.Fatalf("the running lease is ended: %s", got.State)
	}
	if got := f.leaseRow(running); got.Detail == nil || *got.Detail != "ended by ops@qits: target lab went into maintenance" {
		t.Fatalf("detail %v", got.Detail)
	}
	if got := f.leaseRow(preparer); got.State != "RUNNING" {
		t.Fatalf("the preparer is left alone: %s", got.State)
	}
	if n := len(f.allocEvents("TargetMaintenanceStarted")); n != 1 {
		t.Fatalf("started %d times", n)
	}
	again, err := f.svc.SweepMaintenance(f.ctx, f.lab, from.Add(2*time.Minute), nil)
	if err != nil || again.Started || again.Ended || len(again.EndedLeases) != 0 {
		t.Fatalf("a second sweep does nothing: %+v %v", again, err)
	}
	// The end passes: the window is cleared and the end announced by time.
	swept, err := f.svc.SweepMaintenance(f.ctx, f.lab, until.Add(time.Minute), nil)
	if err != nil || !swept.Ended {
		t.Fatalf("swept %+v %v", swept, err)
	}
	ended := f.allocEvents("TargetMaintenanceEnded")
	if len(ended) != 1 || ended[0]["endedBy"] != nil {
		t.Fatalf("ended by time: %v", ended)
	}
	row, _ := f.q.GetTarget(f.ctx, f.lab)
	if row.MaintenanceStartsAt != nil || row.MaintenanceAnnouncedAt != nil {
		t.Fatalf("the window does not linger: %+v", row)
	}
	// An unknown target is nothing to sweep.
	if s, err := f.svc.SweepMaintenance(f.ctx, ids.New().String(), now, nil); err != nil || s.Started || s.Ended {
		t.Fatalf("unknown target: %+v %v", s, err)
	}
}

func TestAllocMaintenanceAnEndWindowSetByTheClockNamesTheSystem(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	if _, err := f.pool.Exec(f.ctx, `update target set maintenance_starts_at=$2, maintenance_leases='END', maintenance_reason='disk swap' where id=$1`, f.lab, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	lease := f.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &f.lab, nil, "GRANTED")
	swept, err := f.svc.SweepMaintenance(f.ctx, f.lab, now, &targets.Operator{Actor: "someone-else", Roles: "r"})
	if err != nil || !swept.Started || len(swept.EndedLeases) != 1 || swept.EndedLeases[0] != lease {
		t.Fatalf("swept %+v %v", swept, err)
	}
	got := f.leaseRow(lease)
	if got.Detail == nil || *got.Detail != "ended by qits-system: target lab went into maintenance (disk swap)" {
		t.Fatalf("detail %v", got.Detail)
	}
}

func TestAllocMaintenanceTheDoorsRefuseWhatTheyCannotKeep(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	past := now.Add(-time.Minute)
	nobody := ids.New().String()
	long := strings.Repeat("x", targets.MaintenanceReasonMax+1)

	_, err := f.svc.SetMaintenance(f.ctx, f.lab, nil, nil, &long, nil, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "at most 1024 characters")
	_, err = f.svc.SetMaintenance(f.ctx, f.lab, nil, nil, nil, allocStr("pause"), allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "DRAIN (running leases finish, the default) or END")
	_, err = f.svc.SetMaintenance(f.ctx, f.lab, nil, &past, nil, nil, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "until is after its start and after now")
	_, err = f.svc.SetMaintenance(f.ctx, nobody, nil, nil, nil, allocStr(" "), allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "No target")
	_, err = f.svc.ClearMaintenance(f.ctx, nobody, allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "No target")

	start, end := targets.TimeOfDay(22*time.Hour), targets.TimeOfDay(6*time.Hour)
	_, err = f.svc.AddMaintenanceSchedule(f.ctx, f.lab, targets.WeekdaySet{}, start, end, nil, nil, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "names its time zone")
	_, err = f.svc.AddMaintenanceSchedule(f.ctx, f.lab, targets.WeekdaySet{}, start, end, allocStr("Mars/Olympus"), nil, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "Not a time zone: Mars/Olympus")
	_, err = f.svc.AddMaintenanceSchedule(f.ctx, f.lab, targets.WeekdaySet{}, start, end, allocStr("UTC"), &long, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "at most 1024 characters")
	_, err = f.svc.AddMaintenanceSchedule(f.ctx, nobody, targets.WeekdaySet{}, start, end, allocStr("UTC"), nil, allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "No target")
	_, err = f.svc.ListMaintenanceSchedules(f.ctx, nobody)
	allocWantErr(t, err, http.StatusNotFound, "")

	err = f.svc.RemoveMaintenanceSchedule(f.ctx, nobody, ids.New().String(), allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "No target")
	err = f.svc.RemoveMaintenanceSchedule(f.ctx, f.lab, "not-a-uuid", allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "Target lab has no maintenance schedule not-a-uuid")
	err = f.svc.RemoveMaintenanceSchedule(f.ctx, f.lab, ids.New().String(), allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "has no maintenance schedule")
	if nf := f.allocAudit(f.lab, targets.AuditMaintenanceScheduleRemove); len(nf) != 2 || nf[0].Outcome != "NOT_FOUND" {
		t.Fatalf("a remove that finds nothing is audited: %+v", nf)
	}
	// A schedule of another target is not this one's.
	other, err := f.svc.AddMaintenanceSchedule(f.ctx, f.lab2, targets.WeekdaySet{}, start, end, allocStr("UTC"), nil, allocOps, now)
	if err != nil {
		t.Fatal(err)
	}
	err = f.svc.RemoveMaintenanceSchedule(f.ctx, f.lab, other.ID, allocOps, now)
	allocWantErr(t, err, http.StatusNotFound, "has no maintenance schedule")
}

func TestAllocMaintenanceARecurringWindowIsAddedListedAndRemoved(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	// A window around now, every day, so it holds at once whatever the hour.
	start := targets.TimeOfDay(time.Duration(now.Add(-time.Hour).Hour()) * time.Hour)
	end := targets.TimeOfDay(time.Duration(now.Add(2*time.Hour).Hour()) * time.Hour)
	added, err := f.svc.AddMaintenanceSchedule(f.ctx, f.lab, targets.WeekdaySet{}, start, end, allocStr(" UTC "), allocStr("nightly"), allocOps, now)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(added.Days) != 7 || added.Zone != "UTC" || added.NextStartsAt == nil || *added.Reason != "nightly" {
		t.Fatalf("added %+v", added)
	}
	if started := f.allocEvents("TargetMaintenanceStarted"); len(started) != 1 || started[0]["kind"] != "SCHEDULED" || started[0]["scheduleId"] != added.ID {
		t.Fatalf("a schedule holding now starts at once: %v", started)
	}
	if a := f.allocAudit(f.lab, targets.AuditMaintenanceScheduleAdd); len(a) != 1 || a[0].Outcome != "ADDED" || !strings.Contains(*a[0].Detail, "days 1,2,3,4,5,6,7") {
		t.Fatalf("audit %+v", a)
	}
	list, err := f.svc.ListMaintenanceSchedules(f.ctx, f.lab)
	if err != nil || len(list) != 1 || list[0].ID != added.ID {
		t.Fatalf("list %+v %v", list, err)
	}
	v, err := f.svc.GetTargetView(f.ctx, f.lab)
	if err != nil || !v.Maintenance.Active || len(v.MaintenanceSchedules) != 1 {
		t.Fatalf("view %+v %v", v.Maintenance, err)
	}
	// A lease pinned to it waits and says why.
	queued := f.lease("WORKSPACE", "qits-workspaces", "qits", nil, nil, nil, "QUEUED")
	if _, err := f.pool.Exec(f.ctx, "update lease set pin_target_id=$2 where id=$1", queued, f.lab); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Pass(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.leaseRow(queued); got.State != "QUEUED" || got.Detail == nil || !strings.HasPrefix(*got.Detail, "target lab is in maintenance until ") || !strings.HasSuffix(*got.Detail, "(nightly)") {
		t.Fatalf("queued lease %s %v", got.State, got.Detail)
	}

	if err := f.svc.RemoveMaintenanceSchedule(f.ctx, f.lab, strings.ToUpper(added.ID), allocOps, now); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if ended := f.allocEvents("TargetMaintenanceEnded"); len(ended) != 1 || ended[0]["endedBy"] != allocOps.Actor {
		t.Fatalf("the remove ends it: %v", ended)
	}
	if r := f.allocAudit(f.lab, targets.AuditMaintenanceScheduleRemove); len(r) != 1 || r[0].Outcome != "REMOVED" {
		t.Fatalf("audit %+v", r)
	}
	if list, _ := f.svc.ListMaintenanceSchedules(f.ctx, f.lab); len(list) != 0 {
		t.Fatalf("still listed: %+v", list)
	}
}

func TestAllocMaintenanceATargetHoldsAtMostItsSchedules(t *testing.T) {
	f := newOfflineFleet(t)
	now := time.Now().UTC()
	tomorrow := (now.Weekday() + 2) % 7
	var days targets.WeekdaySet
	days[tomorrow] = true
	for i := 0; i < targets.MaintenanceSchedulesMax; i++ {
		if _, err := f.svc.AddMaintenanceSchedule(f.ctx, f.lab, days, targets.TimeOfDay(time.Hour), targets.TimeOfDay(2*time.Hour), allocStr("Europe/Berlin"), nil, allocOps, now); err != nil {
			t.Fatalf("schedule %d: %v", i, err)
		}
	}
	_, err := f.svc.AddMaintenanceSchedule(f.ctx, f.lab, days, targets.TimeOfDay(time.Hour), targets.TimeOfDay(2*time.Hour), allocStr("Europe/Berlin"), nil, allocOps, now)
	allocWantErr(t, err, http.StatusBadRequest, "holds 32 maintenance schedules already")
	if len(f.allocEvents("TargetMaintenanceStarted")) != 0 {
		t.Fatal("a window on another day holds nothing now")
	}
}

func TestAllocMaintenanceATickThatCannotReadIsLoggedNotRaised(t *testing.T) {
	f := newOfflineFleet(t)
	if _, err := f.pool.Exec(f.ctx, `alter table target_maintenance_schedule rename to tms_gone`); err != nil {
		t.Fatal(err)
	}
	if moved := f.svc.MaintenanceTick(f.ctx, time.Now().UTC()); len(moved) != 0 {
		t.Fatalf("moved %v", moved)
	}
	if _, err := f.svc.SweepMaintenance(f.ctx, f.lab, time.Now().UTC(), nil); err == nil {
		t.Fatal("a sweep that cannot read the schedules fails")
	}
	if _, err := f.pool.Exec(f.ctx, `alter table target rename to target_gone`); err != nil {
		t.Fatal(err)
	}
	if moved := f.svc.MaintenanceTick(f.ctx, time.Now().UTC()); moved != nil {
		t.Fatalf("moved %v", moved)
	}
}
