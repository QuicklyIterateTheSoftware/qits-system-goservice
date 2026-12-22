package server

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// /system/api/targets/{id}/maintenance (qits-3705): a person sets, shows and clears a target's
// maintenance windows. Whoever may change a target's settings may change them, and every change is
// a target_audit row with who and when. See targets.SetMaintenance for what a window does.

type setTargetMaintenanceRequest struct {
	StartsAt *string `json:"startsAt"`
	Until    *string `json:"until"`
	Reason   *string `json:"reason"`
	Leases   *string `json:"leases"`
	// EndLeases true is Leases END.
	EndLeases *bool `json:"endLeases"`
}

type addTargetMaintenanceScheduleRequest struct {
	Days   []string `json:"days"`
	Start  *string  `json:"start"`
	End    *string  `json:"end"`
	Zone   *string  `json:"zone"`
	Reason *string  `json:"reason"`
}

func (s *Server) handleSetTargetMaintenance(w http.ResponseWriter, r *http.Request) {
	var req setTargetMaintenanceRequest
	if err := decodeJSON(r, &req); err != nil {
		syserr.WriteError(w, err)
		return
	}
	id := r.PathValue("id")
	if req.EndLeases != nil {
		mode := targets.MaintenanceDrain
		if *req.EndLeases {
			mode = targets.MaintenanceEnd
		}
		if req.Leases != nil && !strings.EqualFold(strings.TrimSpace(*req.Leases), mode) {
			syserr.WriteError(w, syserr.BadRequest("endLeases and leases say different things; give one of them"))
			return
		}
		req.Leases = &mode
	}
	now := time.Now()
	startsAt, err := maintenanceInstant("startsAt", req.StartsAt, now)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	from := now
	if startsAt != nil {
		from = *startsAt
	}
	until, err := maintenanceInstant("until", req.Until, from)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.SetMaintenance(r.Context(), id, startsAt, until, req.Reason, req.Leases, callerOperator(r), now)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleClearTargetMaintenance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := s.deps.Targets.ClearMaintenance(r.Context(), id, callerOperator(r), time.Now())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleListTargetMaintenanceSchedules(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rows, err := s.deps.Targets.ListMaintenanceSchedules(r.Context(), id)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleAddTargetMaintenanceSchedule(w http.ResponseWriter, r *http.Request) {
	var req *addTargetMaintenanceScheduleRequest
	if err := decodeJSON(r, &req); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if req == nil {
		syserr.WriteError(w, syserr.BadRequest("A maintenance schedule needs a start, an end and a zone"))
		return
	}
	id := r.PathValue("id")
	days, err := maintenanceDays(req.Days)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	start, err := maintenanceTime("start", req.Start)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	end, err := maintenanceTime("end", req.End)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.AddMaintenanceSchedule(r.Context(), id, days, start, end, req.Zone, req.Reason, callerOperator(r), time.Now())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusCreated, v)
}

func (s *Server) handleRemoveTargetMaintenanceSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.deps.Targets.RemoveMaintenanceSchedule(r.Context(), id, r.PathValue("scheduleId"), callerOperator(r), time.Now()); err != nil {
		syserr.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
