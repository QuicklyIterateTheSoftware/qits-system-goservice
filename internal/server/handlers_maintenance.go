package server

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// /system/api/targets/{id}/maintenance (qits-3705): a person sets, shows and clears a target's
// maintenance windows. Whoever may change a target's settings may change them, and every change is
// a target_audit row with who and when. See targets.SetMaintenance for what a window does.

func (s *Server) handleSetTargetMaintenance(ctx context.Context, call apigen.SetTargetMaintenanceCall) (none apigen.SetTargetMaintenanceAnswer, _ error) {
	r := requestOf(ctx)
	req, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	leases, err := member[*string](req.Leases, "setTargetMaintenanceRequest", "leases")
	if err != nil {
		return none, err
	}
	id := call.ID()
	if req.EndLeases != nil {
		mode := apigen.TargetMaintenanceLeasesDrain.String()
		if *req.EndLeases {
			mode = apigen.TargetMaintenanceLeasesEnd.String()
		}
		if leases != nil && !strings.EqualFold(strings.TrimSpace(*leases), mode) {
			return none, syserr.BadRequest("endLeases and leases say different things; give one of them")
		}
		leases = &mode
	}
	now := time.Now()
	startsAt, err := maintenanceInstant("startsAt", req.StartsAt, now)
	if err != nil {
		return none, err
	}
	from := now
	if startsAt != nil {
		from = *startsAt
	}
	until, err := maintenanceInstant("until", req.Until, from)
	if err != nil {
		return none, err
	}
	v, err := s.deps.Targets.SetMaintenance(ctx, id, startsAt, until, req.Reason, leases, callerOperator(r), now)
	if err != nil {
		return none, err
	}
	return apigen.SetTargetMaintenance200(v), nil
}

func (s *Server) handleClearTargetMaintenance(ctx context.Context, call apigen.ClearTargetMaintenanceCall) (none apigen.ClearTargetMaintenanceAnswer, _ error) {
	r := requestOf(ctx)
	id := call.ID()
	v, err := s.deps.Targets.ClearMaintenance(ctx, id, callerOperator(r), time.Now())
	if err != nil {
		return none, err
	}
	return apigen.ClearTargetMaintenance200(v), nil
}

func (s *Server) handleListTargetMaintenanceSchedules(ctx context.Context, call apigen.ListTargetMaintenanceSchedulesCall) (none apigen.ListTargetMaintenanceSchedulesAnswer, _ error) {
	id := call.ID()
	rows, err := s.deps.Targets.ListMaintenanceSchedules(ctx, id)
	if err != nil {
		return none, err
	}
	return apigen.ListTargetMaintenanceSchedules200(rows), nil
}

func (s *Server) handleAddTargetMaintenanceSchedule(ctx context.Context, call apigen.AddTargetMaintenanceScheduleCall) (none apigen.AddTargetMaintenanceScheduleAnswer, _ error) {
	r := requestOf(ctx)
	req, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	if noBody(ctx) {
		return none, syserr.BadRequest("A maintenance schedule needs a start, an end and a zone")
	}
	id := call.ID()
	given, err := member[[]string](req.Days, "", "days")
	if err != nil {
		return none, err
	}
	days, err := maintenanceDays(given)
	if err != nil {
		return none, err
	}
	start, err := maintenanceTime("start", req.Start)
	if err != nil {
		return none, err
	}
	end, err := maintenanceTime("end", req.End)
	if err != nil {
		return none, err
	}
	v, err := s.deps.Targets.AddMaintenanceSchedule(ctx, id, days, start, end, req.Zone, req.Reason, callerOperator(r), time.Now())
	if err != nil {
		return none, err
	}
	return apigen.AddTargetMaintenanceSchedule201(v), nil
}

func (s *Server) handleRemoveTargetMaintenanceSchedule(ctx context.Context, call apigen.RemoveTargetMaintenanceScheduleCall) (none apigen.RemoveTargetMaintenanceScheduleAnswer, _ error) {
	r := requestOf(ctx)
	id := call.ID()
	if err := s.deps.Targets.RemoveMaintenanceSchedule(ctx, id, call.ScheduleID(), callerOperator(r), time.Now()); err != nil {
		return none, err
	}
	return apigen.RemoveTargetMaintenanceSchedule204(), nil
}

// --- parsing ----------------------------------------------------------------------------------

// maintenanceInstant reads an ISO-8601 instant with an offset, or a duration that counts from from;
// nil when absent or blank.
func maintenanceInstant(member string, given *string, from time.Time) (*time.Time, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return nil, nil
	}
	raw := strings.TrimSpace(*given)
	if d, ok := maintenanceDuration(raw); ok {
		if d <= 0 {
			return nil, syserr.BadRequest(member + " as a duration is longer than zero; not " + *given)
		}
		t := from.Add(d)
		return &t, nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, strings.ToUpper(raw)); err == nil {
			return &t, nil
		}
	}
	return nil, syserr.BadRequest(member + " is an ISO-8601 instant such as 2026-12-17T18:00:00Z, or a duration such as 2h, 90m, 1d, 1h30m or PT2H; not " + *given)
}

var (
	reDuration     = regexp.MustCompile(`(?i)^(?:[0-9]{1,9}[dhms]\s*)+$`)
	reDurationPart = regexp.MustCompile(`(?i)([0-9]+)([dhms])`)
)

// longestWindow keeps a duration far from the overflow of time.Duration.
const longestWindow = 100 * 365 * 24 * time.Hour

// maintenanceDuration reads 30m, 2h, 1d or 1h30m, or an ISO-8601 duration such as PT2H.
func maintenanceDuration(text string) (time.Duration, bool) {
	if nanos, ok := parseISODuration(text); ok {
		if nanos > float64(longestWindow) || nanos < -float64(longestWindow) {
			return 0, false
		}
		return time.Duration(nanos), true
	}
	if !reDuration.MatchString(text) {
		return 0, false
	}
	units := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute, "s": time.Second}
	var total time.Duration
	for _, part := range reDurationPart.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.ParseInt(part[1], 10, 64)
		unit := units[strings.ToLower(part[2])]
		if n > int64(longestWindow/unit) {
			return 0, false
		}
		if total += time.Duration(n) * unit; total > longestWindow {
			return 0, false
		}
	}
	return total, true
}

// maintenanceTime reads a time of day, HH:mm.
func maintenanceTime(member string, given *string) (targets.TimeOfDay, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return 0, syserr.BadRequest("A maintenance schedule needs its " + member + ", HH:mm")
	}
	text := strings.TrimSpace(*given)
	if len(text) > 1 && text[1] == ':' { // 9:00 is 09:00
		text = "0" + text
	}
	t, ok := targets.ParseTimeOfDay(text)
	if !ok {
		return 0, syserr.BadRequest(member + " is a time of day, HH:mm; not " + *given)
	}
	return t, nil
}

// maintenanceDays reads MONDAY..SUNDAY or MON..SUN, any case; empty when none are given.
func maintenanceDays(given []string) (targets.WeekdaySet, error) {
	var days targets.WeekdaySet
	for _, day := range given {
		d, ok := targets.ParseWeekday(day)
		if !ok {
			return days, syserr.BadRequest("A day is MONDAY..SUNDAY or MON..SUN; not " + day)
		}
		days[d] = true
	}
	return days, nil
}
