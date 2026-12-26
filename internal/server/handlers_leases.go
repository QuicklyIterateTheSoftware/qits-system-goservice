package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// --- Leases ---

func (s *Server) handleListLeases(ctx context.Context, call apigen.ListLeasesCall) (none apigen.ListLeasesAnswer, _ error) {
	r := requestOf(ctx)
	var filter targets.LeaseFilter
	if v := strings.TrimSpace(given(call.State())); v != "" {
		st, ok := targets.ParseLeaseState(v)
		if !ok {
			return none, syserr.BadRequest("unknown lease state: " + v)
		}
		str := st
		filter.State = &str
	}
	if v := strings.TrimSpace(given(call.SlotType())); v != "" {
		st, ok := targets.ParseSlotType(v)
		if !ok {
			return none, syserr.BadRequest("unknown slotType: " + v)
		}
		str := st
		filter.SlotType = &str
	}
	target := call.TargetID()
	targetID, err := s.optionalTargetRef(r, &target)
	if err != nil {
		return none, err
	}
	filter.TargetID = targetID
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) {
		owner := s.ownerApp(r)
		filter.OwnerApp = &owner
	} else if v := strings.TrimSpace(call.OwnerApp()); v != "" {
		filter.OwnerApp = &v
	}
	rows, err := s.deps.Targets.ListLeases(ctx, filter)
	if err != nil {
		return none, err
	}
	return apigen.ListLeases200(rows), nil
}

func leaseInput(b apigen.CreateLeaseRequest) (in targets.CreateLeaseInput, err error) {
	const name = "CreateLeaseInput"
	in = targets.CreateLeaseInput{
		SlotType: b.SlotType, OwnerRef: b.OwnerRef, ProjectID: b.ProjectID, WorkKey: b.WorkKey, Priority: int(orZero(b.Priority)),
		PinTargetID: b.PinTargetID, Adopt: b.Adopt, AvoidTargetID: b.AvoidTargetID, ReleaseMemory: intPtr(b.ReleaseMemory),
		Holder: b.Holder, Reserved: orZero(b.Reserved),
	}
	if b.Repository != nil {
		in.Repository = &targets.RepositoryInput{ProjectID: b.Repository.ProjectID, Name: b.Repository.Name}
	}
	if in.Spec, err = member[map[string]any](b.Spec, name, "spec"); err != nil {
		return in, err
	}
	if in.ImageBuild, err = member[map[string]any](b.ImageBuild, name, "imageBuild"); err != nil {
		return in, err
	}
	in.Requires, err = member[[]string](b.Requires, name, "requires")
	return in, err
}

func (s *Server) handleCreateLease(ctx context.Context, call apigen.CreateLeaseCall) (none apigen.CreateLeaseAnswer, _ error) {
	r := requestOf(ctx)
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	in, err := leaseInput(body)
	if err != nil {
		return none, err
	}
	for _, ref := range []**string{&in.PinTargetID, &in.AvoidTargetID} {
		id, err := s.optionalTargetRef(r, *ref)
		if err != nil {
			return none, err
		}
		*ref = id
	}
	v, err := s.deps.Targets.CreateLease(ctx, s.ownerApp(r), in)
	if err != nil {
		return none, err
	}
	return apigen.CreateLease201(v), nil
}

func (s *Server) handleGetLease(ctx context.Context, call apigen.GetLeaseCall) (none apigen.GetLeaseAnswer, _ error) {
	r := requestOf(ctx)
	v, err := s.deps.Targets.GetLeaseView(ctx, call.ID())
	if err != nil {
		return none, err
	}
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) && v.OwnerApp != s.ownerApp(r) {
		return none, syserr.LeaseNotFound(call.ID())
	}
	return apigen.GetLease200(v), nil
}

func (s *Server) handleEndLease(ctx context.Context, call apigen.EndLeaseCall) (none apigen.EndLeaseAnswer, _ error) {
	r := requestOf(ctx)
	reason := strings.TrimSpace(call.Reason())
	var v targets.LeaseView
	var err error
	if isOperator(r) {
		v, err = s.deps.Targets.EndLeaseByOperator(ctx, call.ID(), callerOperator(r), reason)
	} else {
		v, err = s.deps.Targets.EndLeaseByOwner(ctx, call.ID(), s.ownerApp(r), reason)
	}
	if err != nil {
		return none, err
	}
	return apigen.EndLease200(v), nil
}

func (s *Server) handleReplaceLeaseSpec(ctx context.Context, call apigen.ReplaceLeaseSpecCall) (none apigen.ReplaceLeaseSpecAnswer, _ error) {
	r := requestOf(ctx)
	given, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	raw, err := member[map[string]any](given, "", "")
	if err != nil {
		return none, err
	}
	spec := raw
	if inner, ok := raw["spec"].(map[string]any); ok {
		spec = inner
	}
	v, err := s.deps.Targets.ReplaceLeaseSpec(ctx, call.ID(), s.ownerApp(r), spec)
	if err != nil {
		return none, err
	}
	return apigen.ReplaceLeaseSpec200(v), nil
}

func (s *Server) handleResizeLease(ctx context.Context, call apigen.ResizeLeaseMemoryCall) (none apigen.ResizeLeaseMemoryAnswer, _ error) {
	r := requestOf(ctx)
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	v, err := s.deps.Targets.ResizeLease(ctx, call.ID(), s.ownerApp(r), intPtr(body.MemoryMb))
	if err != nil {
		return none, err
	}
	return apigen.ResizeLeaseMemory200(v), nil
}

func (s *Server) handleReprioritizeLease(ctx context.Context, call apigen.SetLeasePriorityCall) (none apigen.SetLeasePriorityAnswer, _ error) {
	r := requestOf(ctx)
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	v, err := s.deps.Targets.ReprioritizeLease(ctx, call.ID(), s.ownerApp(r), intPtr(body.Priority))
	if err != nil {
		return none, err
	}
	return apigen.SetLeasePriority200(v), nil
}

func (s *Server) handleRefreshLease(ctx context.Context, call apigen.RefreshLeaseCall) (none apigen.RefreshLeaseAnswer, _ error) {
	r := requestOf(ctx)
	var v targets.LeaseView
	var err error
	if isOperator(r) {
		v, err = s.deps.Targets.RefreshLeaseByOperator(ctx, call.ID(), callerOperator(r))
	} else {
		v, err = s.deps.Targets.RefreshLeaseByOwner(ctx, call.ID(), s.ownerApp(r))
	}
	if err != nil {
		return none, err
	}
	return apigen.RefreshLease200(v), nil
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

// keptElsewhere tells whether err says that a person's lease is not here, so that qits-workspaces may
// keep it. Temporary (qits-5350), see peers.WorkspacesClient.
func keptElsewhere(err error, id, holder string) bool {
	var refusal *syserr.Error
	return holder != "" && errors.As(err, &refusal) && refusal.Code == syserr.NoSuchLease && uuid.Validate(id) == nil
}

func (s *Server) handleClaimLease(ctx context.Context, call apigen.ClaimLeaseCall) (none apigen.ClaimLeaseAnswer, _ error) {
	r := requestOf(ctx)
	in, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	holder := holderSubject(r)
	v, err := s.deps.Targets.ClaimLease(ctx, call.ID(), holder, targets.ClaimInput{Claimant: in.Claimant, Host: in.Host})
	if keptElsewhere(err, call.ID(), holder) {
		v, err = s.deps.Workspaces.ClaimLease(ctx, r.Header.Get("Authorization"), call.ID(), in.Claimant, in.Host)
	}
	if err != nil {
		return none, err
	}
	// The spec carries secrets.
	return apigen.ClaimLease200(v).With("Cache-Control", "no-store"), nil
}

func (s *Server) handleReportLease(ctx context.Context, call apigen.ReportLeaseCall) (none apigen.ReportLeaseAnswer, _ error) {
	r := requestOf(ctx)
	in, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	state, err := member[string](in.State, "ReportInput", "state")
	if err != nil {
		return none, err
	}
	holder := holderSubject(r)
	v, err := s.deps.Targets.ReportLease(ctx, call.ID(), holder, targets.ReportInput{Claimant: in.Claimant, State: state, Detail: in.Detail, ExitCode: intPtr(in.ExitCode)})
	if keptElsewhere(err, call.ID(), holder) {
		v, err = s.deps.Workspaces.ReportLease(ctx, r.Header.Get("Authorization"), call.ID(), in.Claimant, state, in.Detail, in.ExitCode)
	}
	if err != nil {
		return none, err
	}
	return apigen.ReportLease200(v), nil
}

// --- Lease Execs ---

func (s *Server) handleListLeaseExecs(ctx context.Context, call apigen.ListLeaseExecsCall) (none apigen.ListLeaseExecsAnswer, _ error) {
	var keyPtr *string
	if k := strings.TrimSpace(call.Key()); k != "" {
		keyPtr = &k
	}
	rows, err := s.deps.Targets.ListLeaseExecs(ctx, call.ID(), keyPtr)
	if err != nil {
		return none, err
	}
	return apigen.ListLeaseExecs200(rows), nil
}

func (s *Server) handleStartLeaseExec(ctx context.Context, call apigen.StartLeaseExecCall) (none apigen.StartLeaseExecAnswer, _ error) {
	r := requestOf(ctx)
	b, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	in := targets.StartExecInput{Argv: b.Argv, Script: b.Script, Env: b.Env, Workdir: b.Workdir, WorkKey: b.WorkKey, Key: b.Key,
		SecretEnv: orZero(b.SecretEnv), SecretFiles: orZero(b.SecretFiles),
	}
	v, created, err := s.deps.Targets.StartLeaseExec(ctx, call.ID(), s.ownerApp(r), isOperator(r), in)
	if err != nil {
		return none, err
	}
	if created {
		return apigen.StartLeaseExec201(v), nil
	}
	return apigen.StartLeaseExec200(v), nil
}

func (s *Server) handleGetLeaseExec(ctx context.Context, call apigen.GetLeaseExecCall) (none apigen.GetLeaseExecAnswer, _ error) {
	v, err := s.deps.Targets.GetLeaseExecView(ctx, call.ID(), call.ExecID())
	if err != nil {
		return none, err
	}
	return apigen.GetLeaseExec200(v), nil
}

func (s *Server) handleLeaseExecLogPage(ctx context.Context, call apigen.LeaseExecLogPageCall) (none apigen.LeaseExecLogPageAnswer, _ error) {
	r := requestOf(ctx)
	var cursor int64
	if raw := strings.TrimSpace(call.Cursor()); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return none, syserr.BadRequest("cursor must be a non-negative integer")
		}
		cursor = n
	}
	page, err := s.deps.Targets.ReadLeaseExecLog(ctx, call.ID(), call.ExecID(), s.ownerApp(r), isOperator(r), cursor)
	if err != nil {
		return none, err
	}
	return apigen.LeaseExecLogPage200(page), nil
}

func (s *Server) handleCancelLeaseExec(ctx context.Context, call apigen.CancelLeaseExecCall) (none apigen.CancelLeaseExecAnswer, _ error) {
	r := requestOf(ctx)
	v, err := s.deps.Targets.CancelLeaseExec(ctx, call.ID(), call.ExecID(), s.ownerApp(r), isOperator(r))
	if err != nil {
		return none, err
	}
	return apigen.CancelLeaseExec200(v), nil
}

// --- Release Preparer ---

func (s *Server) handleGetReleasePreparer(ctx context.Context, call apigen.GetReleasePreparerCall) (none apigen.GetReleasePreparerAnswer, _ error) {
	v, err := s.deps.Targets.GetReleasePreparer(ctx)
	if err != nil {
		return none, err
	}
	return apigen.GetReleasePreparer200(v), nil
}

func (s *Server) handlePutReleasePreparer(ctx context.Context, call apigen.PutReleasePreparerCall) (none apigen.PutReleasePreparerAnswer, _ error) {
	r := requestOf(ctx)
	given, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	raw, err := member[map[string]any](given, "", "")
	if err != nil {
		return none, err
	}
	spec := raw
	if inner, ok := raw["spec"].(map[string]any); ok {
		spec = inner
	}
	v, err := s.deps.Targets.PutReleasePreparer(ctx, s.ownerApp(r), spec)
	if err != nil {
		return none, err
	}
	return apigen.PutReleasePreparer200(v), nil
}

func (s *Server) handleDeleteReleasePreparer(ctx context.Context, call apigen.DeleteReleasePreparerCall) (none apigen.DeleteReleasePreparerAnswer, _ error) {
	r := requestOf(ctx)
	if err := s.deps.Targets.DeleteReleasePreparer(ctx, s.ownerApp(r), isOperator(r)); err != nil {
		return none, err
	}
	v, err := s.deps.Targets.GetReleasePreparer(ctx)
	if err != nil {
		return none, err
	}
	return apigen.DeleteReleasePreparer200(v), nil
}

// --- Work Volumes ---

func (s *Server) handleListWorkVolumes(ctx context.Context, call apigen.ListWorkVolumesCall) (none apigen.ListWorkVolumesAnswer, _ error) {
	r := requestOf(ctx)
	var ownerPtr *string
	target := call.TargetID()
	targetPtr, err := s.optionalTargetRef(r, &target)
	if err != nil {
		return none, err
	}
	if !isOperator(r) && !s.hasAnyRole(r, []string{roleAgent}) {
		own := s.ownerApp(r)
		ownerPtr = &own
	} else if v := strings.TrimSpace(call.OwnerApp()); v != "" {
		ownerPtr = &v
	}
	rows, err := s.deps.Targets.ListWorkVolumes(ctx, ownerPtr, targetPtr)
	if err != nil {
		return none, err
	}
	return apigen.ListWorkVolumes200(rows), nil
}

// workVolumeBody is what older callers send in the body of a hold instead of its query. The document
// has no body, so the handler reads it itself.
type workVolumeBody struct {
	TargetID *string  `json:"targetId"`
	Force    bool     `json:"force"`
	Requires []string `json:"requires"`
}

func (s *Server) handleHoldWorkVolume(ctx context.Context, call apigen.HoldWorkVolumeCall) (none apigen.HoldWorkVolumeAnswer, _ error) {
	r := requestOf(ctx)
	var body workVolumeBody
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		err = json.Unmarshal(raw, &body)
	}
	if err := unreadable(err); err != nil {
		return none, err
	}
	// The documented door takes targetId and force as query parameters (qits-system-service's
	// WorkVolumeController); the body is still read for callers that sent them there.
	if q := r.URL.Query(); q.Has("targetId") || q.Has("force") {
		if v := strings.TrimSpace(call.TargetID()); v != "" {
			body.TargetID = &v
		}
		if q.Has("force") {
			// Only true forces, in any case: not a 1, and not one with spaces around it.
			body.Force = strings.EqualFold(q.Get("force"), "true")
		}
	}
	// qits-4171: requires, repeated or comma separated, puts a new volume only on a target that
	// reports those capabilities.
	if q := r.URL.Query(); q.Has("requires") {
		body.Requires = nil
		for _, v := range call.Requires() {
			for _, c := range strings.Split(v, ",") {
				if c = strings.TrimSpace(c); c != "" {
					body.Requires = append(body.Requires, c)
				}
			}
		}
	}
	targetID, err := s.optionalTargetRef(r, body.TargetID)
	if err != nil {
		return none, err
	}
	v, created, err := s.deps.Targets.HoldWorkVolume(ctx, s.ownerApp(r), call.WorkKey(), targetID, body.Force, body.Requires)
	if err != nil {
		return none, err
	}
	if created {
		return apigen.HoldWorkVolume201(v), nil
	}
	return apigen.HoldWorkVolume200(v), nil
}

func (s *Server) handlePurgeOwnWorkVolume(ctx context.Context, call apigen.PurgeWorkVolumeCall) (none apigen.PurgeWorkVolumeAnswer, _ error) {
	r := requestOf(ctx)
	v, deleted, err := s.deps.Targets.PurgeWorkVolume(ctx, s.ownerApp(r), call.WorkKey(), false)
	if err != nil {
		return none, err
	}
	if deleted {
		return apigen.PurgeWorkVolume204(), nil
	}
	return apigen.PurgeWorkVolume202(v), nil
}

func (s *Server) handlePurgeOperatorWorkVolume(ctx context.Context, call apigen.PurgeWorkVolumeAsOperatorCall) (none apigen.PurgeWorkVolumeAsOperatorAnswer, _ error) {
	v, deleted, err := s.deps.Targets.PurgeWorkVolume(ctx, call.OwnerApp(), call.WorkKey(), true)
	if err != nil {
		return none, err
	}
	if deleted {
		return apigen.PurgeWorkVolumeAsOperator204(), nil
	}
	return apigen.PurgeWorkVolumeAsOperator202(v), nil
}

// --- Lease Logs & Log Page ---

// LeaseLogs is the log of a lease's container as docker wrote it.
func (s *Server) LeaseLogs(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) handleLeaseLogPage(ctx context.Context, call apigen.LeaseLogPageCall) (none apigen.LeaseLogPageAnswer, _ error) {
	r := requestOf(ctx)
	leaseID := call.ID()
	l, err := s.deps.Targets.GetLease(ctx, leaseID)
	if err != nil {
		return none, err
	}
	if !isOperator(r) && l.OwnerApp != s.ownerApp(r) {
		return none, syserr.LeaseNotFound(leaseID)
	}
	if err := targets.RefuseAdhocLogs(l); err != nil {
		return none, err
	}
	st, _ := targets.ParseSlotType(l.SlotType)
	if !targets.UsesReleaseMemory(st) {
		return none, syserr.Conflict(syserr.NotAReleaseLease, "Lease "+leaseID+" is "+l.SlotType+"; only a RELEASE or IMAGE_BUILD lease has a step log page")
	}
	afterStr := strings.TrimSpace(call.After())
	cursorStr := strings.TrimSpace(call.Cursor())
	if afterStr != "" && cursorStr != "" {
		return none, syserr.BadRequest("ask with after or with cursor, not both")
	}
	var since *string
	var fromTime *time.Time
	var fromSeen int64
	if cursorStr != "" {
		idx := strings.LastIndexByte(cursorStr, '~')
		if idx <= 0 {
			return none, syserr.BadRequest("cursor is the cursor of a page before, not " + cursorStr)
		}
		seen, perr := strconv.ParseInt(cursorStr[idx+1:], 10, 64)
		ts, terr := time.Parse(time.RFC3339Nano, cursorStr[:idx])
		if perr != nil || seen < 0 || terr != nil {
			return none, syserr.BadRequest("cursor is the cursor of a page before, not " + cursorStr)
		}
		fromTime = &ts
		fromSeen = seen
		sVal := ts.UTC().Format(time.RFC3339Nano)
		since = &sVal
	} else if afterStr != "" {
		ts, terr := time.Parse(time.RFC3339Nano, afterStr)
		if terr != nil {
			return none, syserr.BadRequest("after is an RFC 3339 instant, not " + afterStr)
		}
		fromTime = &ts
		fromSeen = 1<<62 - 1
		sVal := ts.UTC().Format(time.RFC3339Nano)
		since = &sVal
	}

	if l.TargetID == nil {
		code := "STEP_LOG_GONE"
		if l.State == apigen.ListLeasesStateQueued.String() || l.State == apigen.ListLeasesStateGranted.String() {
			code = "STEP_NOT_STARTED"
		}
		return none, syserr.New(http.StatusNotFound, code, "Lease "+leaseID+" is on no target ("+l.State+")")
	}

	container, err := s.findLeaseContainer(r, *l.TargetID, leaseID)
	if err != nil {
		return none, logPageCallRefusal(err, leaseID)
	}
	if container == "" {
		code := "STEP_LOG_GONE"
		if l.State == apigen.ListLeasesStateQueued.String() || l.State == apigen.ListLeasesStateGranted.String() {
			code = "STEP_NOT_STARTED"
		}
		return none, syserr.New(http.StatusNotFound, code, noLeaseContainer(leaseID))
	}
	res, err := s.runTargetDocker(r, *l.TargetID, &leaseID, "LOG_PAGE", &container, nil, since, nil, nil)
	if err != nil {
		return none, logPageCallRefusal(err, leaseID)
	}

	body := ""
	if res.Body != nil {
		body = *res.Body
	}
	page := buildLogPage(leaseID, body, res.Truncated, fromTime, fromSeen)
	return apigen.LeaseLogPage200(page), nil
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
