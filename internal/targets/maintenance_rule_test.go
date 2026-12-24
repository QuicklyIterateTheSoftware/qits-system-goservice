package targets

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// MaintenanceWindowsTest as a table (qits-3705): whether a target is in maintenance at a given
// instant, asked of its ad hoc window and its schedules, in their own zones, over midnight and
// across days; and how a refusal words it. 2026-12-17 is a Thursday.

func mwAt(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return v
}

func mwZone(t *testing.T, id string) *time.Location {
	t.Helper()
	loc, ok := LoadMaintenanceZone(id)
	if !ok {
		t.Fatalf("zone %s", id)
	}
	return loc
}

func mwDays(days ...time.Weekday) WeekdaySet {
	var s WeekdaySet
	for _, d := range days {
		s[d] = true
	}
	return s
}

func mwSchedule(t *testing.T, days WeekdaySet, start, end string, zone *time.Location, reason string) *RecurringWindow {
	t.Helper()
	from, ok := ParseTimeOfDay(start)
	if !ok {
		t.Fatalf("start %s", start)
	}
	to, ok := ParseTimeOfDay(end)
	if !ok {
		t.Fatalf("end %s", end)
	}
	return &RecurringWindow{ID: ids.New().String(), Days: days, Start: from, End: to, Zone: zone, Reason: reason, CreatedBy: "alice"}
}

func mwStatus(t *testing.T, adHoc *AdHocWindow, recurring []*RecurringWindow, now string) MaintenanceStatus {
	t.Helper()
	return MaintenanceStatusAt(adHoc, recurring, mwAt(t, now))
}

func mwEqualTime(t *testing.T, what string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// --- ad hoc -----------------------------------------------------------------------------------

func TestMaintenanceAnAdHocWindowHoldsFromItsStartUntilItsEnd(t *testing.T) {
	until := mwAt(t, "2026-12-17T18:00:00Z")
	setAt := mwAt(t, "2026-12-17T09:00:00Z")
	window := &AdHocWindow{
		StartsAt: mwAt(t, "2026-12-17T10:00:00Z"), Until: &until, Reason: "kernel upgrade",
		Leases: "DRAIN", SetBy: "alice", SetAt: &setAt,
	}
	if mwStatus(t, window, nil, "2026-12-17T09:59:59Z").Active {
		t.Error("not yet")
	}
	during := mwStatus(t, window, nil, "2026-12-17T10:00:00Z")
	if !during.Active || during.Kind != apigen.TargetMaintenanceKindAdHoc || during.Reason != "kernel upgrade" ||
		during.StartedBy != "alice" || during.Leases != "DRAIN" || during.ScheduleID != "" {
		t.Errorf("during = %+v", during)
	}
	mwEqualTime(t, "startedAt", during.StartedAt, mwAt(t, "2026-12-17T10:00:00Z"))
	mwEqualTime(t, "until", during.Until, until)
	if mwStatus(t, window, nil, "2026-12-17T18:00:00Z").Active {
		t.Error("over at its end")
	}
	if !window.OverAt(until) {
		t.Error("OverAt its end")
	}
}

func TestMaintenanceAnAdHocWindowWithoutAnEndHoldsUntilCleared(t *testing.T) {
	window := &AdHocWindow{StartsAt: mwAt(t, "2026-12-17T10:00:00Z"), Leases: "END", SetBy: "bob"}
	years := mwStatus(t, window, nil, "2029-01-01T00:00:00Z")
	if !years.Active || years.Until != nil || years.Leases != "END" {
		t.Errorf("years = %+v", years)
	}
	if window.OverAt(mwAt(t, "2029-01-01T00:00:00Z")) {
		t.Error("never over")
	}
}

// --- scheduled --------------------------------------------------------------------------------

func TestMaintenanceAScheduleIsReadInItsOwnZone(t *testing.T) {
	// 02:00-04:00 Tokyo is 17:00-19:00Z the day before; 02:00-04:00 New York (EST) is 07:00-09:00Z.
	tokyo := mwSchedule(t, AllWeekdays(), "02:00", "04:00", mwZone(t, "Asia/Tokyo"), "backups")
	newYork := mwSchedule(t, AllWeekdays(), "02:00", "04:00", mwZone(t, "America/New_York"), "")
	both := []*RecurringWindow{tokyo, newYork}
	inTokyo := mwStatus(t, nil, both, "2026-12-16T18:00:00Z")
	if !inTokyo.Active || inTokyo.Kind != apigen.TargetMaintenanceKindScheduled || inTokyo.ScheduleID != tokyo.ID || inTokyo.Reason != "backups" {
		t.Errorf("inTokyo = %+v", inTokyo)
	}
	mwEqualTime(t, "startedAt", inTokyo.StartedAt, mwAt(t, "2026-12-16T17:00:00Z"))
	mwEqualTime(t, "until", inTokyo.Until, mwAt(t, "2026-12-16T19:00:00Z"))
	if inTokyo.Leases != "DRAIN" {
		t.Error("a scheduled window always drains")
	}
	inNewYork := mwStatus(t, nil, both, "2026-12-17T08:30:00Z")
	if inNewYork.ScheduleID != newYork.ID {
		t.Errorf("inNewYork = %+v", inNewYork)
	}
	mwEqualTime(t, "until", inNewYork.Until, mwAt(t, "2026-12-17T09:00:00Z"))
	if mwStatus(t, nil, both, "2026-12-17T12:00:00Z").Active {
		t.Error("noon holds nothing")
	}
}

func TestMaintenanceAWindowOverMidnightBelongsToTheDayItStarts(t *testing.T) {
	// Friday 22:00 to Saturday 06:00, Berlin (CET, +01:00), and only on Fridays.
	friday := []*RecurringWindow{mwSchedule(t, mwDays(time.Friday), "22:00", "06:00", mwZone(t, "Europe/Berlin"), "")}
	if mwStatus(t, nil, friday, "2026-12-18T20:59:00Z").Active {
		t.Error("Fri 21:59")
	}
	late := mwStatus(t, nil, friday, "2026-12-18T21:00:00Z")
	if !late.Active {
		t.Error("Fri 22:00")
	}
	mwEqualTime(t, "Sat 06:00 Berlin", late.Until, mwAt(t, "2026-12-19T05:00:00Z"))
	if !mwStatus(t, nil, friday, "2026-12-19T04:59:00Z").Active {
		t.Error("Sat 05:59")
	}
	if mwStatus(t, nil, friday, "2026-12-19T05:00:00Z").Active {
		t.Error("Sat 06:00")
	}
	// Thursday night does not start one: only the day it starts on counts.
	if mwStatus(t, nil, friday, "2026-12-17T23:00:00Z").Active {
		t.Error("Fri 00:00")
	}
	if mwStatus(t, nil, friday, "2026-12-19T21:30:00Z").Active {
		t.Error("Sat 22:30")
	}
}

func TestMaintenanceAWeeklyWindowHoldsOnlyOnItsDays(t *testing.T) {
	weekdays := mwSchedule(t, mwDays(time.Monday, time.Wednesday), "09:00", "10:00", mwZone(t, "UTC"), "")
	if !mwStatus(t, nil, []*RecurringWindow{weekdays}, "2026-12-16T09:30:00Z").Active {
		t.Error("Wednesday")
	}
	if mwStatus(t, nil, []*RecurringWindow{weekdays}, "2026-12-17T09:30:00Z").Active {
		t.Error("Thursday")
	}
	mwEqualTime(t, "Monday", weekdays.NextStartAfter(mwAt(t, "2026-12-17T09:30:00Z")), mwAt(t, "2026-12-21T09:00:00Z"))
}

func TestMaintenanceAnEndEqualToTheStartIsAWholeDay(t *testing.T) {
	sunday := mwSchedule(t, mwDays(time.Sunday), "00:00", "00:00", mwZone(t, "UTC"), "")
	noon := mwStatus(t, nil, []*RecurringWindow{sunday}, "2026-12-20T12:00:00Z")
	if !noon.Active {
		t.Fatal("Sunday noon")
	}
	mwEqualTime(t, "until", noon.Until, mwAt(t, "2026-12-21T00:00:00Z"))
}

func TestMaintenanceADaylightSavingNightIsMeasuredInLocalTime(t *testing.T) {
	// 2026-03-29 Berlin moves from +01:00 to +02:00 at 02:00: 01:00-05:00 local is 00:00-03:00Z.
	night := mwSchedule(t, AllWeekdays(), "01:00", "05:00", mwZone(t, "Europe/Berlin"), "")
	during := mwStatus(t, nil, []*RecurringWindow{night}, "2026-03-29T02:30:00Z")
	if !during.Active {
		t.Fatal("during")
	}
	mwEqualTime(t, "startedAt", during.StartedAt, mwAt(t, "2026-03-29T00:00:00Z"))
	mwEqualTime(t, "until", during.Until, mwAt(t, "2026-03-29T03:00:00Z"))
}

// --- together ---------------------------------------------------------------------------------

func TestMaintenanceWindowsThatFollowOneAnotherReadAsOneMaintenance(t *testing.T) {
	// Every night 22:00-02:00 UTC, then an ad hoc window 02:00-04:00 on top: until 04:00.
	nightly := []*RecurringWindow{mwSchedule(t, AllWeekdays(), "22:00", "02:00", mwZone(t, "UTC"), "nightly")}
	until := mwAt(t, "2026-12-18T04:00:00Z")
	after := &AdHocWindow{StartsAt: mwAt(t, "2026-12-18T01:00:00Z"), Until: &until, Reason: "patch", Leases: "DRAIN", SetBy: "bob"}
	atMidnight := mwStatus(t, after, nightly, "2026-12-18T00:00:00Z")
	if atMidnight.Kind != apigen.TargetMaintenanceKindScheduled {
		t.Error("the ad hoc one has not started yet")
	}
	mwEqualTime(t, "chained into the ad hoc one", atMidnight.Until, until)
	both := mwStatus(t, after, nightly, "2026-12-18T01:30:00Z")
	if both.Kind != apigen.TargetMaintenanceKindAdHoc || both.Reason != "patch" {
		t.Errorf("the ad hoc one first: %+v", both)
	}
	mwEqualTime(t, "the earliest start", both.StartedAt, mwAt(t, "2026-12-17T22:00:00Z"))
	// Whole days every day chain day after day: the end is where the chain gives up, far ahead.
	always := []*RecurringWindow{mwSchedule(t, AllWeekdays(), "00:00", "00:00", mwZone(t, "UTC"), "")}
	far := mwStatus(t, nil, always, "2026-12-17T12:00:00Z")
	if far.Until == nil || !far.Until.After(mwAt(t, "2027-01-01T00:00:00Z")) {
		t.Errorf("far until = %v", far.Until)
	}
}

func TestMaintenanceAScheduleWithoutAKnownZoneHoldsNothing(t *testing.T) {
	if got := MaintenanceStatusAt(nil, []*RecurringWindow{nil}, mwAt(t, "2026-12-17T00:00:00Z")); got != (MaintenanceStatus{}) {
		t.Errorf("got %+v", got)
	}
}

// --- the words --------------------------------------------------------------------------------

func TestMaintenanceARefusalSaysUntilWhen(t *testing.T) {
	now := mwAt(t, "2026-12-17T12:00:00Z")
	today := mwAt(t, "2026-12-17T18:00:00Z")
	tomorrow := mwAt(t, "2026-12-18T06:00:00Z")
	cases := []struct {
		status MaintenanceStatus
		want   string
	}{
		{MaintenanceStatus{Active: true, Kind: apigen.TargetMaintenanceKindAdHoc, StartedAt: &now, Until: &today, StartedBy: "a", Leases: "DRAIN"},
			"target ws-proof is in maintenance until 18:00Z"},
		{MaintenanceStatus{Active: true, Kind: apigen.TargetMaintenanceKindScheduled, Reason: "kernel upgrade", StartedAt: &now, Until: &tomorrow, StartedBy: "a", Leases: "DRAIN"},
			"target ws-proof is in maintenance until 2026-12-18 06:00Z (kernel upgrade)"},
		{MaintenanceStatus{Active: true, Kind: apigen.TargetMaintenanceKindAdHoc, StartedAt: &now, StartedBy: "a", Leases: "END"},
			"target ws-proof is in maintenance until cleared"},
		{MaintenanceStatus{}, ""},
	}
	for _, c := range cases {
		if got := DescribeMaintenance("ws-proof", c.status, now); got != c.want {
			t.Errorf("DescribeMaintenance(%+v) = %q, want %q", c.status, got, c.want)
		}
	}
}

// --- the Go side of the Java types ------------------------------------------------------------

func TestMaintenanceTimesAndDaysReadAndWriteAsJava(t *testing.T) {
	for in, want := range map[string]string{"22:00": "22:00", "06:00:00": "06:00", "06:00:30": "06:00:30", "00:00:00.5": "00:00:00.500"} {
		got, ok := ParseTimeOfDay(in)
		if !ok || got.String() != want {
			t.Errorf("ParseTimeOfDay(%q) = %v %v, want %s", in, got, ok, want)
		}
		if back := TimeOfDayOf(got.PgTime()); back != got {
			t.Errorf("%s through Postgres = %v", in, back)
		}
	}
	for _, bad := range []string{"25:00", "6:00", "22", "22:60", "noon"} {
		if _, ok := ParseTimeOfDay(bad); ok {
			t.Errorf("ParseTimeOfDay(%q) read", bad)
		}
	}
	days := mwDays(time.Sunday, time.Monday, time.Saturday)
	if got := FormatMaintenanceDays(days); got != "1,6,7" {
		t.Errorf("FormatMaintenanceDays = %s", got)
	}
	if got := ParseMaintenanceDays("1,6,7,x,9"); got != days {
		t.Errorf("ParseMaintenanceDays = %v", got)
	}
	if got := days.Names(); len(got) != 3 || got[0] != "MONDAY" || got[2] != "SUNDAY" {
		t.Errorf("Names = %v", got)
	}
	for in, want := range map[string]time.Weekday{"saturday": time.Saturday, "SAT": time.Saturday, " mon ": time.Monday} {
		if got, ok := ParseWeekday(in); !ok || got != want {
			t.Errorf("ParseWeekday(%q) = %v %v", in, got, ok)
		}
	}
	if _, ok := ParseWeekday("FUNDAY"); ok {
		t.Error("FUNDAY read")
	}
	if _, ok := LoadMaintenanceZone("Mars/Olympus"); ok {
		t.Error("Mars/Olympus read")
	}
	if got := javaInstant(mwAt(t, "2026-12-17T18:00:00Z")); got != "2026-12-17T18:00:00Z" {
		t.Errorf("javaInstant = %s", got)
	}
}
