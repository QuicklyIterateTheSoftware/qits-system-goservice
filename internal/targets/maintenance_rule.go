package targets

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	// The runtime image need not carry a zoneinfo database for a schedule's IANA zone.
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgtype"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// Whether a target is in maintenance now, by this rule and no other (qits-3705). Pure: the clock is
// a parameter, so placement, the reads and the sweep all ask the same question at the time they
// run, and nothing has to fire for a window to start or end.
//
// A target has at most one ad hoc window (AdHocWindow: from StartsAt to Until, or until cleared by
// hand when Until is nil) and any number of recurring ones (RecurringWindow: on given days from a
// start to an end time, local time in an IANA zone; an end at or before the start is the next day,
// equal is a whole day). It is in maintenance while any of them is active. Back-to-back or
// overlapping windows read as one: MaintenanceStatus.Until is when the last of the chain ends, and
// MaintenanceStatus.StartedAt the earliest start among the windows active now.

const (
	// MaintenanceDrain: running leases finish; nothing new is granted. The default, and every
	// scheduled window's.
	MaintenanceDrain = "DRAIN"
	// MaintenanceEnd: running leases are ended when the window starts; nothing new is granted. Ad hoc
	// only.
	MaintenanceEnd = "END"

	// MaintenanceAdHoc and MaintenanceScheduled say which kind of window holds the target.
	MaintenanceAdHoc     = "AD_HOC"
	MaintenanceScheduled = "SCHEDULED"

	// maintenanceChainLimit is the most windows a chain is followed through before its end is called
	// where it got to.
	maintenanceChainLimit = 64
)

// AdHocWindow is a target's ad hoc window as set.
type AdHocWindow struct {
	StartsAt time.Time
	Until    *time.Time
	Reason   string
	Leases   string
	SetBy    string
	SetAt    *time.Time
}

// ActiveAt reports whether it is active at at.
func (a AdHocWindow) ActiveAt(at time.Time) bool {
	return !at.Before(a.StartsAt) && (a.Until == nil || at.Before(*a.Until))
}

// OverAt reports whether it is over at at: its end has passed.
func (a AdHocWindow) OverAt(at time.Time) bool {
	return a.Until != nil && !at.Before(*a.Until)
}

// AdHocOf is the row's ad hoc window, or nil when it holds none.
func AdHocOf(t store.Target) *AdHocWindow {
	if t.MaintenanceStartsAt == nil {
		return nil
	}
	leases := MaintenanceDrain
	if t.MaintenanceLeases != nil {
		leases = *t.MaintenanceLeases
	}
	return &AdHocWindow{
		StartsAt: *t.MaintenanceStartsAt,
		Until:    t.MaintenanceUntil,
		Reason:   strOrEmpty(t.MaintenanceReason),
		Leases:   leases,
		SetBy:    strOrEmpty(t.MaintenanceSetBy),
		SetAt:    t.MaintenanceSetAt,
	}
}

// TimeOfDay is a local time of day, as java.time.LocalTime: an offset from midnight below 24 hours.
type TimeOfDay time.Duration

var reTimeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])(?::([0-5][0-9])(?:\.([0-9]{1,9}))?)?$`)

// ParseTimeOfDay reads HH:mm, HH:mm:ss or HH:mm:ss.fraction, as java.time.LocalTime.parse does.
func ParseTimeOfDay(s string) (TimeOfDay, bool) {
	m := reTimeOfDay.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	d := time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute
	if m[3] != "" {
		sec, _ := strconv.Atoi(m[3])
		d += time.Duration(sec) * time.Second
	}
	if m[4] != "" {
		frac := m[4] + strings.Repeat("0", 9-len(m[4]))
		ns, _ := strconv.Atoi(frac)
		d += time.Duration(ns)
	}
	return TimeOfDay(d), true
}

// String words it as java.time.LocalTime.toString: HH:mm, then :ss and a fraction only when set.
func (t TimeOfDay) String() string {
	d := time.Duration(t)
	h := int(d / time.Hour)
	mi := int(d % time.Hour / time.Minute)
	sec := int(d % time.Minute / time.Second)
	ns := int(d % time.Second)
	out := fmt.Sprintf("%02d:%02d", h, mi)
	if sec == 0 && ns == 0 {
		return out
	}
	out += fmt.Sprintf(":%02d", sec)
	switch {
	case ns == 0:
	case ns%int(time.Millisecond) == 0:
		out += fmt.Sprintf(".%03d", ns/int(time.Millisecond))
	case ns%int(time.Microsecond) == 0:
		out += fmt.Sprintf(".%06d", ns/int(time.Microsecond))
	default:
		out += fmt.Sprintf(".%09d", ns)
	}
	return out
}

// PgTime is t as a Postgres time.
func (t TimeOfDay) PgTime() pgtype.Time {
	return pgtype.Time{Microseconds: time.Duration(t).Microseconds(), Valid: true}
}

// TimeOfDayOf reads a Postgres time.
func TimeOfDayOf(t pgtype.Time) TimeOfDay {
	return TimeOfDay(time.Duration(t.Microseconds) * time.Microsecond)
}

// isoWeekdays orders the days of the week as ISO does, Monday first.
var isoWeekdays = []time.Weekday{
	time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday,
}

func isoDay(d time.Weekday) int {
	if d == time.Sunday {
		return 7
	}
	return int(d)
}

// WeekdaySet holds days of the week.
type WeekdaySet [7]bool

// AllWeekdays is every day.
func AllWeekdays() WeekdaySet {
	return WeekdaySet{true, true, true, true, true, true, true}
}

// Has reports whether d is in the set.
func (s WeekdaySet) Has(d time.Weekday) bool { return s[d] }

// Empty reports whether no day is in the set.
func (s WeekdaySet) Empty() bool {
	for _, on := range s {
		if on {
			return false
		}
	}
	return true
}

// Names are the days as java.time.DayOfWeek names, MONDAY..SUNDAY in week order.
func (s WeekdaySet) Names() []string {
	out := []string{}
	for _, d := range isoWeekdays {
		if s[d] {
			out = append(out, strings.ToUpper(d.String()))
		}
	}
	return out
}

// FormatMaintenanceDays is days as stored: ISO day numbers in order, comma-separated.
func FormatMaintenanceDays(s WeekdaySet) string {
	parts := []string{}
	for _, d := range isoWeekdays {
		if s[d] {
			parts = append(parts, strconv.Itoa(isoDay(d)))
		}
	}
	return strings.Join(parts, ",")
}

// ParseMaintenanceDays reads days as stored; an unreadable member is skipped.
func ParseMaintenanceDays(days string) WeekdaySet {
	var out WeekdaySet
	if strings.TrimSpace(days) == "" {
		return out
	}
	for _, member := range strings.Split(days, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(member))
		if err != nil || n < 1 || n > 7 {
			continue
		}
		out[time.Weekday(n%7)] = true
	}
	return out
}

// ParseWeekday reads MONDAY..SUNDAY or MON..SUN, any case; false for anything else.
func ParseWeekday(given string) (time.Weekday, bool) {
	upper := strings.ToUpper(strings.TrimSpace(given))
	if upper == "" {
		return 0, false
	}
	for _, d := range isoWeekdays {
		name := strings.ToUpper(d.String())
		if name == upper || name[:3] == upper {
			return d, true
		}
	}
	return 0, false
}

var zoneCache sync.Map

// LoadMaintenanceZone is the IANA zone named id, or false when it is not one.
func LoadMaintenanceZone(id string) (*time.Location, bool) {
	if id == "" || id == "Local" {
		return nil, false
	}
	if loc, ok := zoneCache.Load(id); ok {
		return loc.(*time.Location), true
	}
	loc, err := time.LoadLocation(id)
	if err != nil {
		return nil, false
	}
	zoneCache.Store(id, loc)
	return loc, true
}

// RecurringWindow is a recurring window.
type RecurringWindow struct {
	ID        string
	Days      WeekdaySet
	Start     TimeOfDay
	End       TimeOfDay
	Zone      *time.Location
	Reason    string
	CreatedBy string
}

// RecurringOf is the row as a window; nil when its zone is no longer one this service knows.
func RecurringOf(row store.TargetMaintenanceSchedule) *RecurringWindow {
	zone, ok := LoadMaintenanceZone(row.Zone)
	if !ok {
		return nil
	}
	return &RecurringWindow{
		ID:        row.ID,
		Days:      ParseMaintenanceDays(row.Days),
		Start:     TimeOfDayOf(row.StartTime),
		End:       TimeOfDayOf(row.EndTime),
		Zone:      zone,
		Reason:    strOrEmpty(row.Reason),
		CreatedBy: row.CreatedBy,
	}
}

// localAt is day (a date in r.Zone, its time ignored) at t, as ZonedDateTime.of resolves it.
func (r RecurringWindow) localAt(year int, month time.Month, day int, t TimeOfDay) time.Time {
	d := time.Duration(t)
	return time.Date(year, month, day,
		int(d/time.Hour), int(d%time.Hour/time.Minute), int(d%time.Minute/time.Second), int(d%time.Second),
		r.Zone)
}

// on is the occurrence that starts on the given local day (whether or not it is one of r.Days).
func (r RecurringWindow) on(year int, month time.Month, day int) MaintenanceWindow {
	from := r.localAt(year, month, day, r.Start)
	endDay := day
	if r.End <= r.Start {
		endDay = day + 1
	}
	to := r.localAt(year, month, endDay, r.End)
	return MaintenanceWindow{
		Kind:       MaintenanceScheduled,
		From:       from.UTC(),
		Until:      ptrTime(to.UTC()),
		Reason:     r.Reason,
		By:         r.CreatedBy,
		Leases:     MaintenanceDrain,
		ScheduleID: r.ID,
	}
}

// ActiveAt is the occurrence active at at, or nil. A window lasts at most a day.
func (r RecurringWindow) ActiveAt(at time.Time) *MaintenanceWindow {
	y, m, d := at.In(r.Zone).Date()
	for _, offset := range []int{-1, 0} {
		day := time.Date(y, m, d+offset, 12, 0, 0, 0, time.UTC)
		if !r.Days.Has(day.Weekday()) {
			continue
		}
		w := r.on(day.Year(), day.Month(), day.Day())
		if w.activeAt(at) {
			return &w
		}
	}
	return nil
}

// NextStartAfter is when the next occurrence starts after at; nil when it has no days.
func (r RecurringWindow) NextStartAfter(at time.Time) *time.Time {
	if r.Days.Empty() {
		return nil
	}
	y, m, d := at.In(r.Zone).Date()
	for offset := -1; offset <= 8; offset++ {
		day := time.Date(y, m, d+offset, 12, 0, 0, 0, time.UTC)
		if !r.Days.Has(day.Weekday()) {
			continue
		}
		w := r.on(day.Year(), day.Month(), day.Day())
		if w.From.After(at) {
			return ptrTime(w.From)
		}
	}
	return nil
}

// MaintenanceWindow is one concrete window: an ad hoc one, or one occurrence of a recurring one.
type MaintenanceWindow struct {
	Kind       string
	From       time.Time
	Until      *time.Time
	Reason     string
	By         string
	Leases     string
	ScheduleID string
}

func (w MaintenanceWindow) activeAt(at time.Time) bool {
	return !at.Before(w.From) && (w.Until == nil || at.Before(*w.Until))
}

// MaintenanceStatus is what holds the target at a time: Active, and when it is, the window that
// holds it (the ad hoc one before any scheduled one), its Reason, who set it (StartedBy), what it
// does to running leases (Leases), the scheduled window's id, when the maintenance began (StartedAt)
// and when it ends (Until, nil: until cleared by hand).
type MaintenanceStatus struct {
	Active     bool
	Kind       string
	Reason     string
	StartedAt  *time.Time
	Until      *time.Time
	StartedBy  string
	Leases     string
	ScheduleID string
}

// activeMaintenanceWindows are the windows of adHoc and recurring active at at, ad hoc first.
func activeMaintenanceWindows(adHoc *AdHocWindow, recurring []*RecurringWindow, at time.Time) []MaintenanceWindow {
	var active []MaintenanceWindow
	if adHoc != nil && adHoc.ActiveAt(at) {
		active = append(active, MaintenanceWindow{
			Kind:   MaintenanceAdHoc,
			From:   adHoc.StartsAt,
			Until:  adHoc.Until,
			Reason: adHoc.Reason,
			By:     adHoc.SetBy,
			Leases: adHoc.Leases,
		})
	}
	for _, r := range recurring {
		if r == nil {
			continue
		}
		if w := r.ActiveAt(at); w != nil {
			active = append(active, *w)
		}
	}
	return active
}

// MaintenanceStatusAt reports whether the target is in maintenance at now, and what holds it.
func MaintenanceStatusAt(adHoc *AdHocWindow, recurring []*RecurringWindow, now time.Time) MaintenanceStatus {
	active := activeMaintenanceWindows(adHoc, recurring, now)
	if len(active) == 0 {
		return MaintenanceStatus{}
	}
	primary := active[0]
	startedAt := primary.From
	for _, w := range active {
		if w.From.Before(startedAt) {
			startedAt = w.From
		}
	}
	until := latestMaintenanceEnd(active)
	// Follow the chain: a window active at the moment the others end carries the maintenance on.
	for i := 0; until != nil && i < maintenanceChainLimit; i++ {
		next := activeMaintenanceWindows(adHoc, recurring, *until)
		if len(next) == 0 {
			break
		}
		later := latestMaintenanceEnd(next)
		if later != nil && !later.After(*until) {
			break
		}
		until = later
	}
	return MaintenanceStatus{
		Active:     true,
		Kind:       primary.Kind,
		Reason:     primary.Reason,
		StartedAt:  ptrTime(startedAt),
		Until:      until,
		StartedBy:  primary.By,
		Leases:     primary.Leases,
		ScheduleID: primary.ScheduleID,
	}
}

// latestMaintenanceEnd is the latest end among windows; nil when one of them has none.
func latestMaintenanceEnd(windows []MaintenanceWindow) *time.Time {
	var latest *time.Time
	for _, w := range windows {
		if w.Until == nil {
			return nil
		}
		if latest == nil || w.Until.After(*latest) {
			latest = w.Until
		}
	}
	return latest
}

// DescribeMaintenance is why a target in maintenance takes nothing, as a refusal and a queued
// lease's detail read: "target ws-proof is in maintenance until 18:00Z (kernel upgrade)" — the time
// alone when it ends on now's UTC day, else with its date; "until cleared" for a window without an
// end. Empty when status is not active.
func DescribeMaintenance(targetName string, status MaintenanceStatus, now time.Time) string {
	if !status.Active {
		return ""
	}
	out := "target " + targetName + " is in maintenance until " + maintenanceUntilWords(status.Until, now)
	if r := strings.TrimSpace(status.Reason); r != "" {
		out += " (" + r + ")"
	}
	return out
}

// maintenanceUntilWords is until as DescribeMaintenance words it.
func maintenanceUntilWords(until *time.Time, now time.Time) string {
	if until == nil {
		return "cleared"
	}
	u := until.UTC()
	n := now.UTC()
	uy, um, ud := u.Date()
	ny, nm, nd := n.Date()
	if uy == ny && um == nm && ud == nd {
		return u.Format("15:04") + "Z"
	}
	return u.Format("2006-01-02 15:04") + "Z"
}

// recurringByTarget groups rows into windows by target, skipping any whose zone is unknown.
func recurringByTarget(rows []store.TargetMaintenanceSchedule) map[string][]*RecurringWindow {
	out := map[string][]*RecurringWindow{}
	for _, row := range rows {
		if w := RecurringOf(row); w != nil {
			out[row.TargetID] = append(out[row.TargetID], w)
		}
	}
	return out
}

// maintenanceStatusOf is whether t is in maintenance at now, given its recurring windows' rows.
func maintenanceStatusOf(t store.Target, rows []store.TargetMaintenanceSchedule, now time.Time) MaintenanceStatus {
	var recurring []*RecurringWindow
	for _, row := range rows {
		if w := RecurringOf(row); w != nil {
			recurring = append(recurring, w)
		}
	}
	return MaintenanceStatusAt(AdHocOf(t), recurring, now)
}

// javaInstant words t as java.time.Instant.toString does: UTC, the fraction in groups of three
// digits and only when set.
func javaInstant(t time.Time) string {
	u := t.UTC()
	base := u.Format("2006-01-02T15:04:05")
	ns := u.Nanosecond()
	switch {
	case ns == 0:
	case ns%int(time.Millisecond) == 0:
		base += fmt.Sprintf(".%03d", ns/int(time.Millisecond))
	case ns%int(time.Microsecond) == 0:
		base += fmt.Sprintf(".%06d", ns/int(time.Microsecond))
	default:
		base += fmt.Sprintf(".%09d", ns)
	}
	return base + "Z"
}

func ptrTime(t time.Time) *time.Time { return &t }
