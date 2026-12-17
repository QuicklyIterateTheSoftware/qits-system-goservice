package server

import (
	"net/http"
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
	if err := targets.RequireTargetID(id); err != nil {
		syserr.WriteError(w, err)
		return
	}
	startsAt, err := maintenanceInstant("startsAt", req.StartsAt)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	until, err := maintenanceInstant("until", req.Until)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.SetMaintenance(r.Context(), id, startsAt, until, req.Reason, req.Leases, callerOperator(r), time.Now())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleClearTargetMaintenance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := targets.RequireTargetID(id); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ClearMaintenance(r.Context(), id, callerOperator(r), time.Now())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleListTargetMaintenanceSchedules(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := targets.RequireTargetID(id); err != nil {
		syserr.WriteError(w, err)
		return
	}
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
	if err := targets.RequireTargetID(id); err != nil {
		syserr.WriteError(w, err)
		return
	}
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
	if err := targets.RequireTargetID(id); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if err := s.deps.Targets.RemoveMaintenanceSchedule(r.Context(), id, r.PathValue("scheduleId"), callerOperator(r), time.Now()); err != nil {
		syserr.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- parsing ----------------------------------------------------------------------------------

// maintenanceInstant reads an ISO-8601 instant with an offset, as OffsetDateTime.parse does; nil
// when absent or blank.
func maintenanceInstant(member string, given *string) (*time.Time, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return nil, nil
	}
	raw := strings.TrimSpace(*given)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return &t, nil
		}
	}
	return nil, syserr.BadRequest(member + " is an ISO-8601 instant such as 2026-12-17T18:00:00Z; not " + *given)
}

// maintenanceTime reads a time of day, HH:mm.
func maintenanceTime(member string, given *string) (targets.TimeOfDay, error) {
	if given == nil || strings.TrimSpace(*given) == "" {
		return 0, syserr.BadRequest("A maintenance schedule needs its " + member + ", HH:mm")
	}
	t, ok := targets.ParseTimeOfDay(strings.TrimSpace(*given))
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
