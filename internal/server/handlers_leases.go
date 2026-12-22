package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// --- Leases ---

func (s *Server) handleListLeases(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var filter targets.LeaseFilter
	if v := strings.TrimSpace(q.Get("state")); v != "" {
		st, ok := targets.ParseLeaseState(v)
		if !ok {
			syserr.WriteError(w, syserr.BadRequest("unknown lease state: "+v))
			return
		}
		str := string(st)
		filter.State = &str
	}
	if v := strings.TrimSpace(q.Get("slotType")); v != "" {
		st, ok := targets.ParseSlotType(v)
		if !ok {
			syserr.WriteError(w, syserr.BadRequest("unknown slotType: "+v))
			return
		}
		str := string(st)
		filter.SlotType = &str
	}
	target := q.Get("targetId")
	targetID, err := s.optionalTargetRef(r, &target)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	filter.TargetID = targetID
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) {
		owner := s.ownerApp(r)
		filter.OwnerApp = &owner
	} else if v := strings.TrimSpace(q.Get("ownerApp")); v != "" {
		filter.OwnerApp = &v
	}
	rows, err := s.deps.Targets.ListLeases(r.Context(), filter)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleCreateLease(w http.ResponseWriter, r *http.Request) {
	var in targets.CreateLeaseInput
	if err := decodeJSON(r, &in); err != nil {
		syserr.WriteError(w, err)
		return
	}
	for _, ref := range []**string{&in.PinTargetID, &in.AvoidTargetID} {
		id, err := s.optionalTargetRef(r, *ref)
		if err != nil {
			syserr.WriteError(w, err)
			return
		}
		*ref = id
	}
	v, err := s.deps.Targets.CreateLease(r.Context(), s.ownerApp(r), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusCreated, v)
}

func (s *Server) handleGetLease(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.GetLeaseView(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) && v.OwnerApp != s.ownerApp(r) {
		syserr.WriteError(w, syserr.LeaseNotFound(r.PathValue("id")))
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleEndLease(w http.ResponseWriter, r *http.Request) {
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	var v targets.LeaseView
	var err error
	if isOperator(r) {
		v, err = s.deps.Targets.EndLeaseByOperator(r.Context(), r.PathValue("id"), callerOperator(r), reason)
	} else {
		v, err = s.deps.Targets.EndLeaseByOwner(r.Context(), r.PathValue("id"), s.ownerApp(r), reason)
	}
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleReplaceLeaseSpec(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		syserr.WriteError(w, err)
		return
	}
	spec := raw
	if inner, ok := raw["spec"].(map[string]any); ok {
		spec = inner
	}
	v, err := s.deps.Targets.ReplaceLeaseSpec(r.Context(), r.PathValue("id"), s.ownerApp(r), spec)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleResizeLease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MemoryMB *int `json:"memoryMb"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ResizeLease(r.Context(), r.PathValue("id"), s.ownerApp(r), body.MemoryMB)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleReprioritizeLease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Priority *int `json:"priority"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ReprioritizeLease(r.Context(), r.PathValue("id"), s.ownerApp(r), body.Priority)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleRefreshLease(w http.ResponseWriter, r *http.Request) {
	var v targets.LeaseView
	var err error
	if isOperator(r) {
		v, err = s.deps.Targets.RefreshLeaseByOperator(r.Context(), r.PathValue("id"), callerOperator(r))
	} else {
		v, err = s.deps.Targets.RefreshLeaseByOwner(r.Context(), r.PathValue("id"), s.ownerApp(r))
	}
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// --- ADHOC leases (qits-4754) ---

// personCredential is the credential_type qits-idp puts in the token of a person who signed in, from
// the CLI, a browser or the app. Nobody can ask for that claim: agents, desks and services get tokens
// without it. A person's git credential has "workstation".
const personCredential = "cli"

// holderSubject is the person who calls: the subject of the token they got by signing in. It is empty
// for every other caller, whatever subject their token names: an agent or a desk (context_kind), a
// token exchanged to act for the person (act), a service, or a caller without a token.
func holderSubject(r *http.Request) string {
	c := auth.ClaimsFrom(r.Context())
	if c == nil || c.CredentialType != personCredential || c.ContextKind != "" || len(c.Act) > 0 || c.HasRole(roleSystem) {
		return ""
	}
	return strings.TrimSpace(c.Subject)
}

func (s *Server) handleClaimLease(w http.ResponseWriter, r *http.Request) {
	var in targets.ClaimInput
	if err := decodeJSON(r, &in); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ClaimLease(r.Context(), r.PathValue("id"), holderSubject(r), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	// The spec carries secrets.
	w.Header().Set("Cache-Control", "no-store")
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleReportLease(w http.ResponseWriter, r *http.Request) {
	var in targets.ReportInput
	if err := decodeJSON(r, &in); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ReportLease(r.Context(), r.PathValue("id"), holderSubject(r), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// --- Lease Execs ---

func (s *Server) handleListLeaseExecs(w http.ResponseWriter, r *http.Request) {
	var keyPtr *string
	if k := strings.TrimSpace(r.URL.Query().Get("key")); k != "" {
		keyPtr = &k
	}
	rows, err := s.deps.Targets.ListLeaseExecs(r.Context(), r.PathValue("id"), keyPtr)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleStartLeaseExec(w http.ResponseWriter, r *http.Request) {
	var in targets.StartExecInput
	if err := decodeJSON(r, &in); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, created, err := s.deps.Targets.StartLeaseExec(r.Context(), r.PathValue("id"), s.ownerApp(r), isOperator(r), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	syserr.WriteJSON(w, status, v)
}

func (s *Server) handleGetLeaseExec(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.GetLeaseExecView(r.Context(), r.PathValue("id"), r.PathValue("execId"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleLeaseExecLogPage(w http.ResponseWriter, r *http.Request) {
	var cursor int64
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			syserr.WriteError(w, syserr.BadRequest("cursor must be a non-negative integer"))
			return
		}
		cursor = n
	}
	page, err := s.deps.Targets.ReadLeaseExecLog(r.Context(), r.PathValue("id"), r.PathValue("execId"), s.ownerApp(r), isOperator(r), cursor)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) handleCancelLeaseExec(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.CancelLeaseExec(r.Context(), r.PathValue("id"), r.PathValue("execId"), s.ownerApp(r), isOperator(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// --- Release Preparer ---

func (s *Server) handleGetReleasePreparer(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.GetReleasePreparer(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handlePutReleasePreparer(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		syserr.WriteError(w, err)
		return
	}
	spec := raw
	if inner, ok := raw["spec"].(map[string]any); ok {
		spec = inner
	}
	v, err := s.deps.Targets.PutReleasePreparer(r.Context(), s.ownerApp(r), spec)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteReleasePreparer(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Targets.DeleteReleasePreparer(r.Context(), s.ownerApp(r), isOperator(r)); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.GetReleasePreparer(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// --- Work Volumes ---

func (s *Server) handleListWorkVolumes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var ownerPtr *string
	target := q.Get("targetId")
	targetPtr, err := s.optionalTargetRef(r, &target)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) {
		own := s.ownerApp(r)
		ownerPtr = &own
	} else if v := strings.TrimSpace(q.Get("ownerApp")); v != "" {
		ownerPtr = &v
	}
	rows, err := s.deps.Targets.ListWorkVolumes(r.Context(), ownerPtr, targetPtr)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleHoldWorkVolume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetID *string  `json:"targetId"`
		Force    bool     `json:"force"`
		Requires []string `json:"requires"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	// The documented door takes targetId and force as query parameters (qits-system-service's
	// WorkVolumeController); the body is still read for callers that sent them there.
	if q := r.URL.Query(); q.Has("targetId") || q.Has("force") {
		if v := strings.TrimSpace(q.Get("targetId")); v != "" {
			body.TargetID = &v
		}
		if q.Has("force") {
			body.Force = strings.EqualFold(q.Get("force"), "true")
		}
	}
	// qits-4171: requires, repeated or comma separated, puts a new volume only on a target that
	// reports those capabilities.
	if q := r.URL.Query(); q.Has("requires") {
		body.Requires = nil
		for _, v := range q["requires"] {
			for _, c := range strings.Split(v, ",") {
				if c = strings.TrimSpace(c); c != "" {
					body.Requires = append(body.Requires, c)
				}
			}
		}
	}
	targetID, err := s.optionalTargetRef(r, body.TargetID)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, created, err := s.deps.Targets.HoldWorkVolume(r.Context(), s.ownerApp(r), r.PathValue("workKey"), targetID, body.Force, body.Requires)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	syserr.WriteJSON(w, status, v)
}

func (s *Server) handlePurgeOwnWorkVolume(w http.ResponseWriter, r *http.Request) {
	v, deleted, err := s.deps.Targets.PurgeWorkVolume(r.Context(), s.ownerApp(r), r.PathValue("workKey"), false)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if deleted {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

func (s *Server) handlePurgeOperatorWorkVolume(w http.ResponseWriter, r *http.Request) {
	v, deleted, err := s.deps.Targets.PurgeWorkVolume(r.Context(), r.PathValue("ownerApp"), r.PathValue("workKey"), true)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if deleted {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

// --- Lease Logs & Log Page ---

func (s *Server) handleLeaseLogs(w http.ResponseWriter, r *http.Request) {
	leaseID := r.PathValue("id")
	op := callerOperator(r)
	var tail *int
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			syserr.WriteError(w, syserr.BadRequest("tail must be a positive integer"))
			return
		}
		tail = &n
	}
	var since *string
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		since = &raw
	}

	l, err := s.deps.Targets.GetLease(r.Context(), leaseID)
	if err != nil {
		outcome := "ERROR"
		var se *syserr.Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			outcome = "NOT_FOUND"
		}
		s.deps.Targets.RecordAudit(r.Context(), op.Actor, op.Roles, nil, &leaseID, "DOCKER_LOGS", nil, nil, outcome, syserr.MessageOf(err))
		syserr.WriteError(w, err)
		return
	}
	if err := targets.RefuseAdhocLogs(l); err != nil {
		s.deps.Targets.RecordAudit(r.Context(), op.Actor, op.Roles, nil, &leaseID, "DOCKER_LOGS", nil, nil, syserr.LeaseIsAdhoc, syserr.MessageOf(err))
		syserr.WriteError(w, err)
		return
	}
	if l.TargetID == nil {
		msg := "Lease " + leaseID + " is on no target (" + l.State + ")"
		s.deps.Targets.RecordAudit(r.Context(), op.Actor, op.Roles, nil, &leaseID, "DOCKER_LOGS", nil, nil, "NOT_FOUND", msg)
		syserr.WriteError(w, syserr.NotFound(msg))
		return
	}
	container, err := s.findLeaseContainer(r, *l.TargetID, leaseID)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if container == "" {
		syserr.WriteError(w, syserr.NotFound(noLeaseContainer(leaseID)))
		return
	}
	res, err := s.runTargetDocker(r, *l.TargetID, &leaseID, "LOGS", &container, tail, since, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	writePlainLog(w, res.Body, res.Truncated)
}

func (s *Server) handleLeaseLogPage(w http.ResponseWriter, r *http.Request) {
	leaseID := r.PathValue("id")
	l, err := s.deps.Targets.GetLease(r.Context(), leaseID)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	if !isOperator(r) && l.OwnerApp != s.ownerApp(r) {
		syserr.WriteError(w, syserr.LeaseNotFound(leaseID))
		return
	}
	if err := targets.RefuseAdhocLogs(l); err != nil {
		syserr.WriteError(w, err)
		return
	}
	st, _ := targets.ParseSlotType(l.SlotType)
	if !st.UsesReleaseMemory() {
		syserr.WriteError(w, syserr.Conflict(syserr.NotAReleaseLease, "Lease "+leaseID+" is "+l.SlotType+"; only a RELEASE or IMAGE_BUILD lease has a step log page"))
		return
	}
	afterStr := strings.TrimSpace(r.URL.Query().Get("after"))
	cursorStr := strings.TrimSpace(r.URL.Query().Get("cursor"))
	if afterStr != "" && cursorStr != "" {
		syserr.WriteError(w, syserr.BadRequest("ask with after or with cursor, not both"))
		return
	}
	var since *string
	var fromTime *time.Time
	var fromSeen int64
	if cursorStr != "" {
		idx := strings.LastIndexByte(cursorStr, '~')
		if idx <= 0 {
			syserr.WriteError(w, syserr.BadRequest("cursor is the cursor of a page before, not "+cursorStr))
			return
		}
		seen, perr := strconv.ParseInt(cursorStr[idx+1:], 10, 64)
		ts, terr := time.Parse(time.RFC3339Nano, cursorStr[:idx])
		if perr != nil || seen < 0 || terr != nil {
			syserr.WriteError(w, syserr.BadRequest("cursor is the cursor of a page before, not "+cursorStr))
			return
		}
		fromTime = &ts
		fromSeen = seen
		sVal := ts.UTC().Format(time.RFC3339Nano)
		since = &sVal
	} else if afterStr != "" {
		ts, terr := time.Parse(time.RFC3339Nano, afterStr)
		if terr != nil {
			syserr.WriteError(w, syserr.BadRequest("after is an RFC 3339 instant, not "+afterStr))
			return
		}
		fromTime = &ts
		fromSeen = 1<<62 - 1
		sVal := ts.UTC().Format(time.RFC3339Nano)
		since = &sVal
	}

	if l.TargetID == nil {
		code := "STEP_LOG_GONE"
		if l.State == string(targets.LeaseQueued) || l.State == string(targets.LeaseGranted) {
			code = "STEP_NOT_STARTED"
		}
		syserr.WriteError(w, syserr.New(http.StatusNotFound, code, "Lease "+leaseID+" is on no target ("+l.State+")"))
		return
	}

	container, err := s.findLeaseContainer(r, *l.TargetID, leaseID)
	if err != nil {
		syserr.WriteError(w, logPageCallRefusal(err, leaseID))
		return
	}
	if container == "" {
		code := "STEP_LOG_GONE"
		if l.State == string(targets.LeaseQueued) || l.State == string(targets.LeaseGranted) {
			code = "STEP_NOT_STARTED"
		}
		syserr.WriteError(w, syserr.New(http.StatusNotFound, code, noLeaseContainer(leaseID)))
		return
	}
	res, err := s.runTargetDocker(r, *l.TargetID, &leaseID, "LOG_PAGE", &container, nil, since, nil, nil)
	if err != nil {
		syserr.WriteError(w, logPageCallRefusal(err, leaseID))
		return
	}

	body := ""
	if res.Body != nil {
		body = *res.Body
	}
	page := buildLogPage(leaseID, body, res.Truncated, fromTime, fromSeen)
	syserr.WriteJSON(w, http.StatusOK, page)
}

func buildLogPage(leaseID, body string, truncated bool, fromTime *time.Time, fromSeen int64) targets.LeaseLogPageView {
	lines := strings.SplitAfter(body, "\n")
	var kept strings.Builder
	var lastStamp *time.Time
	var seenAtFrom int64
	var curStamp *time.Time
	countsByStamp := map[int64]int64{}

	for _, line := range lines {
		if line == "" {
			continue
		}
		st := parseLineStamp(line)
		if st != nil {
			curStamp = st
		}
		if curStamp != nil {
			countsByStamp[curStamp.UnixNano()]++
		}
		if fromTime != nil && curStamp != nil {
			if curStamp.Before(*fromTime) {
				continue
			}
			if curStamp.Equal(*fromTime) {
				if seenAtFrom < fromSeen {
					seenAtFrom++
					continue
				}
			}
		}
		kept.WriteString(line)
		if curStamp != nil {
			cp := *curStamp
			lastStamp = &cp
		}
	}

	var nextAfter *string
	var nextCursor *string
	if lastStamp != nil {
		ns := lastStamp.UTC().Format(time.RFC3339Nano)
		nextAfter = &ns
		cs := ns + "~" + strconv.FormatInt(countsByStamp[lastStamp.UnixNano()], 10)
		nextCursor = &cs
	} else if fromTime != nil {
		t := *fromTime
		if truncated {
			t = t.Add(time.Nanosecond)
			ns := t.UTC().Format(time.RFC3339Nano)
			nextAfter = &ns
			cs := ns + "~0"
			nextCursor = &cs
		} else {
			ns := t.UTC().Format(time.RFC3339Nano)
			nextAfter = &ns
			seen := fromSeen
			if seen >= 1<<62-1 {
				seen = countsByStamp[t.UnixNano()]
			}
			cs := ns + "~" + strconv.FormatInt(seen, 10)
			nextCursor = &cs
		}
	}

	return targets.LeaseLogPageView{
		LeaseID:   leaseID,
		Text:      kept.String(),
		Truncated: truncated,
		Next:      nextAfter,
		Cursor:    nextCursor,
	}
}

func parseLineStamp(line string) *time.Time {
	end := strings.IndexAny(line, " \n")
	if end <= 0 {
		return nil
	}
	ts, err := time.Parse(time.RFC3339Nano, line[:end])
	if err != nil {
		return nil
	}
	return &ts
}

// logPageCallRefusal is the refusal of a log page the runner did not answer: 409 TARGET_UNAVAILABLE
// while the target is not connected, as for a command's log (qits-3969).
func logPageCallRefusal(err error, leaseID string) error {
	var se *syserr.Error
	if errors.As(err, &se) && se.Code == syserr.TargetOffline {
		return syserr.Conflict(syserr.TargetUnavailable, "The runner of lease "+leaseID+"'s target is not connected")
	}
	return err
}

func noLeaseContainer(leaseID string) string {
	return "Lease " + leaseID + " has no container on target"
}

// findLeaseContainer is the name of the lease's container on its target, empty when the runner's
// list holds none. A list that could not be read whole is an error, not an answer: callers take an
// empty name as a log that is gone (qits-4388).
func (s *Server) findLeaseContainer(r *http.Request, targetID, leaseID string) (string, error) {
	res, err := s.deps.Targets.DockerManager().Call(r.Context(), targetID, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if err != nil {
		return "", err
	}
	if res.Status != "OK" {
		return "", mapDockerStatus(res)
	}
	body := ""
	if res.Body != nil {
		body = strings.TrimSpace(*res.Body)
	}
	var rows []map[string]any
	unreadable := res.Truncated
	if strings.HasPrefix(body, "[") {
		unreadable = json.Unmarshal([]byte(body), &rows) != nil || unreadable
	} else {
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				unreadable = true
				continue
			}
			rows = append(rows, row)
		}
	}
	for _, row := range rows {
		if hasLeaseLabel(row["Labels"], leaseID) {
			names, _ := row["Names"].(string)
			first := strings.TrimSpace(strings.Split(names, ",")[0])
			first = strings.TrimPrefix(first, "/")
			if first != "" {
				return first, nil
			}
		}
	}
	if unreadable {
		return "", syserr.BadGateway(syserr.DockerFailed, "the runner's list of containers could not be read whole")
	}
	return "", nil
}

func hasLeaseLabel(raw any, leaseID string) bool {
	want := "qits.system.runner.lease=" + leaseID
	switch v := raw.(type) {
	case string:
		for _, pair := range strings.Split(v, ",") {
			if strings.TrimSpace(pair) == want {
				return true
			}
		}
	case map[string]any:
		if val, ok := v["qits.system.runner.lease"].(string); ok && val == leaseID {
			return true
		}
	}
	return false
}
