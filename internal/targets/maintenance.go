package targets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// A target's maintenance windows (qits-3705): the writes behind the maintenance doors, and the
// sweep that announces a window's start and end.
//
// Whether a target is in maintenance is never stored: MaintenanceStatusAt asks it of the windows at
// the time of each read and each allocation pass, so a scheduled window starts and ends by itself
// and an ad hoc window's end is never late. While one is active the target takes no new lease of
// any type (TargetSlots.Available); its running leases finish (a running release lease's growth is
// still placed), unless an ad hoc window set with leases END has them ended when it starts — once,
// by its setter as an operator, each lease's detail "ended by <who>: target <name> went into
// maintenance[ (<reason>)]" and a LEASE_END audit row. A target's standing release preparer is left
// alone: its runner keeps it, and it takes no new request while the target is in maintenance.
//
// What does need a clock is the announcement: MaintenanceTick (every
// QITS_SYSTEM_TARGETS_MAINTENANCE_CHECK_INTERVAL, and for one target at once after each door)
// compares the windows active now with target.maintenance_announced_at and publishes
// TargetMaintenanceStarted or TargetMaintenanceEnded exactly once, ends an END window's leases, and
// clears an ad hoc window whose end has passed, so it never lingers in a read.
//
// Every change by a person is a target_audit row with who and when (MAINTENANCE_SET, _CLEAR,
// _SCHEDULE_ADD, _SCHEDULE_REMOVE).

const (
	// MaintenanceReasonMax is the longest reason kept.
	MaintenanceReasonMax = 1024
	// MaintenanceSchedulesMax is the most recurring windows one target holds.
	MaintenanceSchedulesMax = 32

	AuditMaintenanceSet            = "MAINTENANCE_SET"
	AuditMaintenanceClear          = "MAINTENANCE_CLEAR"
	AuditMaintenanceScheduleAdd    = "MAINTENANCE_SCHEDULE_ADD"
	AuditMaintenanceScheduleRemove = "MAINTENANCE_SCHEDULE_REMOVE"

	// AuditWorkVolumeLost and AuditLeaseLost are what OfflineTargetsTick writes (qits-3962).
	AuditWorkVolumeLost = "WORK_VOLUME_LOST"
	AuditLeaseLost      = "LEASE_LOST"

	// SystemActor is the actor of what this service does by itself (a deadline, a reconcile).
	SystemActor = "qits-system"
)

// MaintenanceSwept is what one target's sweep did.
type MaintenanceSwept struct {
	Started     bool
	Ended       bool
	EndedLeases []string
}

// RequireTargetID refuses an id that is no UUID as no such target, as the Java doors did.
func RequireTargetID(id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return syserr.NotFound("No target " + id)
	}
	return nil
}

// maintenanceInTx is why t is in maintenance now, as a refusal words it; empty when it is in none.
func (s *Service) maintenanceInTx(ctx context.Context, q *store.Queries, t store.Target) (string, error) {
	rows, err := q.ListMaintenanceSchedulesByTarget(ctx, t.ID)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	return DescribeMaintenance(t.Name, maintenanceStatusOf(t, rows, now), now), nil
}

// --- the ad hoc window ------------------------------------------------------------------------

// SetMaintenance sets targetID's ad hoc window, replacing any it holds: from startsAt (nil: now) to
// until (nil: until cleared), leases DRAIN (nil: the default) or END. Then sweeps the target at
// once, so a window that starts now is announced, and its END leases ended, before this answers.
// 404 for no such target, 400 for an end not after the start and now, an unknown leases or a
// reason over MaintenanceReasonMax.
func (s *Service) SetMaintenance(ctx context.Context, targetID string, startsAt, untilGiven *time.Time, reason, leases *string, op Operator, at time.Time) (TargetView, error) {
	why, err := maintenanceReason(reason)
	if err != nil {
		return TargetView{}, err
	}
	mode, err := maintenanceLeasesMode(leases)
	if err != nil {
		return TargetView{}, err
	}
	// Postgres keeps microseconds: a start stored rounded would not be the now it was set at.
	now := micros(at)
	from := now
	if startsAt != nil {
		from = micros(*startsAt)
	}
	var until *time.Time
	if untilGiven != nil {
		u := micros(*untilGiven)
		until = &u
	}
	if until != nil && (!until.After(from) || !until.After(now)) {
		return TargetView{}, syserr.BadRequest("A maintenance window's until is after its start and after now; not " + javaInstant(*until))
	}
	var target store.Target
	err = s.withTx(ctx, func(q *store.Queries) error {
		if _, gerr := q.GetTargetForUpdate(ctx, targetID); gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return gerr
		}
		var uerr error
		target, uerr = q.SetTargetMaintenance(ctx, store.SetTargetMaintenanceParams{
			ID:                  targetID,
			MaintenanceStartsAt: &from,
			MaintenanceUntil:    until,
			MaintenanceReason:   strOrNil(why),
			MaintenanceLeases:   &mode,
			MaintenanceSetBy:    &op.Actor,
			MaintenanceSetAt:    &now,
		})
		return uerr
	})
	if err != nil {
		return TargetView{}, err
	}
	untilWords := "cleared"
	var untilArg any
	if until != nil {
		untilWords = javaInstant(*until)
		untilArg = untilWords
	}
	args := map[string]any{
		"startsAt": javaInstant(from),
		"until":    untilArg,
		"reason":   strOrNil(why),
		"leases":   mode,
	}
	tid := targetID
	s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditMaintenanceSet, nil, args, "SET",
		"maintenance from "+javaInstant(from)+" until "+untilWords+", leases "+mode)
	s.log.Info(fmt.Sprintf("Target %s (%s) is set in maintenance from %s until %s, leases %s, by %s%s",
		target.Name, targetID, javaInstant(from), untilWords, mode, op.Actor, prefixed(": ", why)))
	if _, err := s.SweepMaintenance(ctx, targetID, now, &op); err != nil {
		s.log.Warn("maintenance sweep after set failed", "targetId", targetID, "error", err)
	}
	s.RequestPass()
	return s.GetTargetView(ctx, targetID)
}

// ClearMaintenance ends targetID's ad hoc window, active or still to start; a no-op (still audited)
// when it holds none. Its recurring windows stay. Then sweeps the target at once, so the end is
// announced before this answers, unless a scheduled window still holds it.
func (s *Service) ClearMaintenance(ctx context.Context, targetID string, op Operator, at time.Time) (TargetView, error) {
	now := micros(at)
	var cleared *AdHocWindow
	var target store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return gerr
		}
		target = row
		cleared = AdHocOf(row)
		return q.ClearTargetMaintenance(ctx, targetID)
	})
	if err != nil {
		return TargetView{}, err
	}
	var args any
	outcome, detail := "NOOP", "no ad hoc maintenance window"
	if cleared != nil {
		var untilArg any
		if cleared.Until != nil {
			untilArg = javaInstant(*cleared.Until)
		}
		args = map[string]any{
			"startsAt": javaInstant(cleared.StartsAt),
			"until":    untilArg,
			"reason":   strOrNil(cleared.Reason),
			"leases":   cleared.Leases,
		}
		outcome, detail = "CLEARED", "ad hoc maintenance window cleared"
	}
	tid := targetID
	s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditMaintenanceClear, nil, args, outcome, detail)
	if cleared != nil {
		s.log.Info(fmt.Sprintf("Target %s (%s)'s ad hoc maintenance window is cleared by %s", target.Name, targetID, op.Actor))
	}
	if _, err := s.SweepMaintenance(ctx, targetID, now, &op); err != nil {
		s.log.Warn("maintenance sweep after clear failed", "targetId", targetID, "error", err)
	}
	s.RequestPass()
	return s.GetTargetView(ctx, targetID)
}

// --- the recurring windows --------------------------------------------------------------------

// ListMaintenanceSchedules is targetID's recurring windows, oldest first; 404 for no such target.
func (s *Service) ListMaintenanceSchedules(ctx context.Context, targetID string) ([]TargetMaintenanceScheduleView, error) {
	if _, err := s.getTarget(ctx, targetID); err != nil {
		return nil, err
	}
	rows, err := s.q.ListMaintenanceSchedulesByTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]TargetMaintenanceScheduleView, 0, len(rows))
	for _, row := range rows {
		out = append(out, MaintenanceScheduleToView(row, now))
	}
	return out, nil
}

// AddMaintenanceSchedule adds a recurring window to targetID: on days (empty: every day) from start
// to end, local time in zone. Then sweeps the target at once. 404 for no such target, 400 for an
// unknown zone, a reason over MaintenanceReasonMax or a target that already holds
// MaintenanceSchedulesMax.
func (s *Service) AddMaintenanceSchedule(ctx context.Context, targetID string, days WeekdaySet, start, end TimeOfDay, zone, reason *string, op Operator, at time.Time) (TargetMaintenanceScheduleView, error) {
	why, err := maintenanceReason(reason)
	if err != nil {
		return TargetMaintenanceScheduleView{}, err
	}
	zoneID, err := maintenanceZone(zone)
	if err != nil {
		return TargetMaintenanceScheduleView{}, err
	}
	on := days
	if on.Empty() {
		on = AllWeekdays()
	}
	now := micros(at)
	var created store.TargetMaintenanceSchedule
	err = s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return gerr
		}
		n, cerr := q.CountMaintenanceSchedulesByTarget(ctx, targetID)
		if cerr != nil {
			return cerr
		}
		if n >= MaintenanceSchedulesMax {
			return syserr.BadRequest(fmt.Sprintf("Target %s holds %d maintenance schedules already, the most it may",
				row.Name, MaintenanceSchedulesMax))
		}
		var ierr error
		created, ierr = q.CreateMaintenanceSchedule(ctx, store.CreateMaintenanceScheduleParams{
			ID:        ids.New().String(),
			TargetID:  targetID,
			Days:      FormatMaintenanceDays(on),
			StartTime: start.PgTime(),
			EndTime:   end.PgTime(),
			Zone:      zoneID,
			Reason:    strOrNil(why),
			CreatedBy: op.Actor,
			CreatedAt: now,
		})
		return ierr
	})
	if err != nil {
		return TargetMaintenanceScheduleView{}, err
	}
	tid, sid := targetID, created.ID
	s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditMaintenanceScheduleAdd, &sid, scheduleArgs(created), "ADDED",
		"maintenance schedule "+describeSchedule(created))
	s.log.Info(fmt.Sprintf("Target %s gets maintenance schedule %s (%s), by %s", targetID, created.ID, describeSchedule(created), op.Actor))
	if _, err := s.SweepMaintenance(ctx, targetID, now, &op); err != nil {
		s.log.Warn("maintenance sweep after schedule add failed", "targetId", targetID, "error", err)
	}
	s.RequestPass()
	return MaintenanceScheduleToView(created, now), nil
}

// RemoveMaintenanceSchedule removes scheduleID (as written) from targetID, then sweeps the target
// at once. 404 for no such target, or no such schedule on it.
func (s *Service) RemoveMaintenanceSchedule(ctx context.Context, targetID, scheduleID string, op Operator, at time.Time) error {
	now := micros(at)
	tid := targetID
	var removed store.TargetMaintenanceSchedule
	err := s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + targetID)
			}
			return gerr
		}
		notFound := syserr.NotFound("Target " + row.Name + " has no maintenance schedule " + scheduleID)
		if _, perr := uuid.Parse(scheduleID); perr != nil {
			return notFound
		}
		schedule, serr := q.GetMaintenanceSchedule(ctx, scheduleID)
		if serr != nil {
			if errors.Is(serr, pgx.ErrNoRows) {
				return notFound
			}
			return serr
		}
		if schedule.TargetID != targetID {
			return notFound
		}
		removed = schedule
		return q.DeleteMaintenanceSchedule(ctx, scheduleID)
	})
	if err != nil {
		var se *syserr.Error
		if errors.As(err, &se) && se.Status == 404 {
			asWritten := scheduleID
			s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditMaintenanceScheduleRemove, &asWritten, nil, "NOT_FOUND", se.Message)
		}
		return err
	}
	sid := removed.ID
	s.RecordAudit(ctx, op.Actor, op.Roles, &tid, nil, AuditMaintenanceScheduleRemove, &sid, scheduleArgs(removed), "REMOVED",
		"maintenance schedule "+describeSchedule(removed))
	s.log.Info(fmt.Sprintf("Target %s's maintenance schedule %s (%s) is removed by %s", targetID, removed.ID, describeSchedule(removed), op.Actor))
	if _, err := s.SweepMaintenance(ctx, targetID, now, &op); err != nil {
		s.log.Warn("maintenance sweep after schedule remove failed", "targetId", targetID, "error", err)
	}
	s.RequestPass()
	return nil
}

func scheduleArgs(row store.TargetMaintenanceSchedule) map[string]any {
	return map[string]any{
		"days":   row.Days,
		"start":  TimeOfDayOf(row.StartTime).String(),
		"end":    TimeOfDayOf(row.EndTime).String(),
		"zone":   row.Zone,
		"reason": row.Reason,
	}
}

// describeSchedule words a schedule as "days 1,2,3 22:00-06:00 Europe/Berlin".
func describeSchedule(row store.TargetMaintenanceSchedule) string {
	return "days " + row.Days + " " + TimeOfDayOf(row.StartTime).String() + "-" + TimeOfDayOf(row.EndTime).String() + " " + row.Zone
}

// --- the sweep --------------------------------------------------------------------------------

// MaintenanceTick is every target's sweep as of now; it never fails. It answers the targets it
// moved.
func (s *Service) MaintenanceTick(ctx context.Context, now time.Time) []string {
	targetIDs, err := s.q.ListTargetIDs(ctx)
	if err != nil {
		s.log.Warn("could not read the targets for their maintenance windows", "error", err)
		return nil
	}
	var moved []string
	for _, id := range targetIDs {
		swept, serr := s.SweepMaintenance(ctx, id, now, nil)
		if serr != nil {
			s.log.Warn("the maintenance windows of a target were not swept", "targetId", id, "error", serr)
			continue
		}
		if swept.Started || swept.Ended || len(swept.EndedLeases) > 0 {
			moved = append(moved, id)
		}
	}
	if len(moved) > 0 {
		// A window that ended admits queued leases; one that started re-words their details.
		s.RequestPass()
	}
	return moved
}

// SweepMaintenance is one target's sweep as of now: an ad hoc window whose end has passed is
// cleared; a start or an end of maintenance not announced yet is announced; an END window that has
// started and not ended its leases yet ends them. by is who caused it (a door's caller), nil for
// the clock: an end it causes names them as endedBy.
func (s *Service) SweepMaintenance(ctx context.Context, targetID string, now time.Time, by *Operator) (MaintenanceSwept, error) {
	var (
		found     bool
		name      string
		status    MaintenanceStatus
		announced *time.Time
		started   bool
		ended     bool
		toEnd     []string
		setBy     string
		reason    string
	)
	err := s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, targetID)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return nil
			}
			return gerr
		}
		found = true
		name = row.Name
		adHoc := AdHocOf(row)
		if adHoc != nil && adHoc.ActiveAt(now) && adHoc.Leases == apigen.TargetMaintenanceLeasesEnd.String() && row.MaintenanceLeasesEndedAt == nil {
			if err := q.UpdateTargetMaintenanceLeasesEndedAt(ctx, store.UpdateTargetMaintenanceLeasesEndedAtParams{
				ID: targetID, MaintenanceLeasesEndedAt: &now,
			}); err != nil {
				return err
			}
			setBy, reason = adHoc.SetBy, adHoc.Reason
			tid := targetID
			leaseIDs, lerr := q.ListLeasesToEndForMaintenance(ctx, &tid)
			if lerr != nil {
				return lerr
			}
			toEnd = leaseIDs
		}
		if adHoc != nil && adHoc.OverAt(now) {
			// qits-3705: the window does not linger once its time is up.
			if err := q.ClearTargetMaintenance(ctx, targetID); err != nil {
				return err
			}
			row.MaintenanceStartsAt, row.MaintenanceUntil, row.MaintenanceReason = nil, nil, nil
			row.MaintenanceLeases, row.MaintenanceSetBy, row.MaintenanceSetAt = nil, nil, nil
			row.MaintenanceLeasesEndedAt = nil
		}
		rows, lerr := q.ListMaintenanceSchedulesByTarget(ctx, targetID)
		if lerr != nil {
			return lerr
		}
		status = maintenanceStatusOf(row, rows, now)
		announced = row.MaintenanceAnnouncedAt
		started = status.Active && announced == nil
		ended = !status.Active && announced != nil
		switch {
		case started:
			return q.UpdateTargetMaintenanceAnnouncedAt(ctx, store.UpdateTargetMaintenanceAnnouncedAtParams{
				ID: targetID, MaintenanceAnnouncedAt: status.StartedAt,
			})
		case ended:
			return q.UpdateTargetMaintenanceAnnouncedAt(ctx, store.UpdateTargetMaintenanceAnnouncedAtParams{
				ID: targetID, MaintenanceAnnouncedAt: nil,
			})
		}
		return nil
	})
	if err != nil || !found {
		return MaintenanceSwept{}, err
	}
	if started {
		untilWords := "cleared"
		if status.Until != nil {
			untilWords = javaInstant(*status.Until)
		}
		s.log.Info(fmt.Sprintf("Target %s (%s) is in maintenance (%s%s) until %s",
			name, targetID, status.Kind, prefixed(": ", status.Reason), untilWords))
		s.events.MaintenanceStarted(ctx, targetID, name, status)
	}
	var endedLeases []string
	if len(toEnd) > 0 {
		why := "target " + name + " went into maintenance"
		if reason != "" {
			why += " (" + reason + ")"
		}
		actor := setBy
		if actor == "" {
			actor = SystemActor
		}
		roles := ""
		if by != nil && by.Actor == setBy {
			roles = by.Roles
		}
		operator := Operator{Actor: actor, Roles: roles}
		for _, id := range toEnd {
			if _, eerr := s.EndLeaseByOperator(ctx, id, operator, why); eerr != nil {
				// ended or deleted meanwhile: nothing left to end
				continue
			}
			endedLeases = append(endedLeases, id)
		}
	}
	if ended {
		endedBy := ""
		if by != nil {
			endedBy = by.Actor
		}
		s.log.Info(fmt.Sprintf("Target %s (%s)'s maintenance ended%s", name, targetID, prefixed(", by ", endedBy)))
		s.events.MaintenanceEnded(ctx, targetID, name, announced, now, endedBy)
	}
	return MaintenanceSwept{Started: started, Ended: ended, EndedLeases: endedLeases}, nil
}

// --- validation -------------------------------------------------------------------------------

func micros(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

func maintenanceReason(given *string) (string, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return "", nil
	}
	reason := strings.TrimSpace(*given)
	if utf8.RuneCountInString(reason) > MaintenanceReasonMax {
		return "", syserr.BadRequest(fmt.Sprintf("A maintenance reason is at most %d characters", MaintenanceReasonMax))
	}
	return reason, nil
}

func maintenanceLeasesMode(given *string) (string, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return apigen.TargetMaintenanceLeasesDrain.String(), nil
	}
	mode := strings.ToUpper(strings.TrimSpace(*given))
	if mode != apigen.TargetMaintenanceLeasesDrain.String() && mode != apigen.TargetMaintenanceLeasesEnd.String() {
		return "", syserr.BadRequest("A maintenance window's leases is DRAIN (running leases finish, the default) or END" +
			" (they are ended when it starts); not " + *given)
	}
	return mode, nil
}

func maintenanceZone(given *string) (string, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return "", syserr.BadRequest("A maintenance schedule names its time zone, an IANA id such as Europe/Berlin")
	}
	id := strings.TrimSpace(*given)
	if _, ok := LoadMaintenanceZone(id); !ok {
		return "", syserr.BadRequest("Not a time zone: " + *given + "; an IANA id such as Europe/Berlin")
	}
	return id, nil
}
