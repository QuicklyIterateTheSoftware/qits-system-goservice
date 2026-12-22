package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const headerTruncated = "X-Qits-Truncated"

// resolveTargetID accepts either a target UUID or a target name (matching DockerDoor.resolve).
func (s *Server) resolveTargetID(r *http.Request, idOrName string) (string, error) {
	t, err := s.resolveTarget(r, idOrName)
	if err != nil {
		return "", err
	}
	return t.ID, nil
}

// resolveTarget is the target a door's {id} names, by UUID or by name.
func (s *Server) resolveTarget(r *http.Request, idOrName string) (store.Target, error) {
	q := s.deps.Targets.Queries()
	if _, err := uuid.Parse(idOrName); err == nil {
		t, err := q.GetTarget(r.Context(), idOrName)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return t, err
		}
	}
	t, err := q.GetTargetByName(r.Context(), idOrName)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Target{}, syserr.NotFound("No target " + idOrName)
	}
	return t, err
}

func (s *Server) runTargetDocker(r *http.Request, targetID string, leaseID *string, op string, name *string, tail *int, since *string, argv []string, timeoutSeconds *int) (protocol.DockerResult, error) {
	req := protocol.DockerRequest{Op: op, Name: name, Tail: tail, Since: since, Argv: argv, TimeoutSeconds: timeoutSeconds}
	return s.runTargetDockerRequest(r, targetID, leaseID, req, mapDockerStatus)
}

// runTargetDockerRequest relays req to the target's runner and records it in the target's audit
// trail; a runner's answer other than OK is turned into the door's refusal by mapStatus.
func (s *Server) runTargetDockerRequest(r *http.Request, targetID string, leaseID *string, req protocol.DockerRequest, mapStatus func(protocol.DockerResult) error) (protocol.DockerResult, error) {
	caller := callerOperator(r)
	auditOp := "DOCKER_" + req.Op
	name := req.Name
	// A host cleanup op's request is its audit row's args, so the trail says what it was asked.
	var args any
	if req.GC != nil {
		args = json.RawMessage(*req.GC)
	}
	res, err := s.deps.Targets.DockerManager().Do(r.Context(), targetID, req)
	if err != nil {
		outcome := "ERROR"
		if se, ok := err.(*syserr.Error); ok && se.Code != "" {
			outcome = se.Code
		}
		s.deps.Targets.RecordAudit(r.Context(), caller.Actor, caller.Roles, &targetID, leaseID, auditOp, name, args, outcome, err.Error())
		return protocol.DockerResult{}, err
	}
	if res.Status != "OK" {
		mapped := mapStatus(res)
		detail := mapped.Error()
		if d := dockerDetail(res); d != "" && !strings.Contains(detail, d) {
			detail += ": " + d
		}
		s.deps.Targets.RecordAudit(r.Context(), caller.Actor, caller.Roles, &targetID, leaseID, auditOp, name, args, res.Status, detail)
		return protocol.DockerResult{}, mapped
	}
	s.deps.Targets.RecordAudit(r.Context(), caller.Actor, caller.Roles, &targetID, leaseID, auditOp, name, args, "OK", "")
	return res, nil
}

// dockerDetail is what the runner said beside a status: its stderr, else its body.
func dockerDetail(res protocol.DockerResult) string {
	if res.Stderr != nil && strings.TrimSpace(*res.Stderr) != "" {
		return strings.TrimSpace(*res.Stderr)
	}
	if res.Body != nil && strings.TrimSpace(*res.Body) != "" {
		return strings.TrimSpace(*res.Body)
	}
	return ""
}

func mapDockerStatus(res protocol.DockerResult) error {
	detail := dockerDetail(res)
	switch res.Status {
	case "NOT_FOUND":
		return syserr.NotFound(detail)
	case "REFUSED":
		return syserr.Forbidden("DOCKER_REFUSED", detail)
	case "TIMEOUT":
		return syserr.GatewayTimeout(syserr.DockerTimeout, detail)
	default:
		return syserr.BadGateway(syserr.DockerFailed, detail)
	}
}

func writePlainLog(w http.ResponseWriter, body *string, truncated bool) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set(headerTruncated, strconv.FormatBool(truncated))
	w.WriteHeader(http.StatusOK)
	if body != nil {
		_, _ = w.Write([]byte(*body))
	}
}

func parseJSONLinesRedacted(body *string) (any, error) {
	text := ""
	if body != nil {
		text = strings.TrimSpace(*body)
	}
	if text == "" {
		return []any{}, nil
	}
	if strings.HasPrefix(text, "[") {
		var arr []any
		if err := json.Unmarshal([]byte(text), &arr); err != nil {
			return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned invalid JSON")
		}
		return redactValue(arr), nil
	}
	out := []any{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var obj any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned invalid JSON line")
		}
		out = append(out, redactValue(obj))
	}
	return out, nil
}

func parseJSONObjectRedacted(body *string) (any, error) {
	text := ""
	if body != nil {
		text = strings.TrimSpace(*body)
	}
	if text == "" {
		return map[string]any{}, nil
	}
	var obj any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned invalid JSON")
	}
	if arr, ok := obj.([]any); ok && len(arr) > 0 {
		return redactValue(arr[0]), nil
	}
	return redactValue(obj), nil
}

func redactValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(x))
		for k, val := range x {
			if k == "Env" {
				if arr, ok := val.([]any); ok {
					red := make([]any, 0, len(arr))
					for _, el := range arr {
						if s, ok := el.(string); ok {
							if eq := strings.IndexByte(s, '='); eq > 0 && protocol.IsSecretKey(s[:eq]) {
								red = append(red, s[:eq]+"=***")
								continue
							}
						}
						red = append(red, el)
					}
					cp[k] = red
					continue
				}
			}
			// A listing row's labels are docker's one "k=v,k=v" string: each secret key's value is
			// masked there too, as Java's DockerRedaction.labelString did.
			if lbl, ok := val.(string); ok && k == "Labels" {
				cp[k] = redactLabelString(lbl)
				continue
			}
			if protocol.IsSecretKey(k) {
				cp[k] = "***"
			} else {
				cp[k] = redactValue(val)
			}
		}
		return cp
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = redactValue(el)
		}
		return out
	default:
		return v
	}
}

// redactLabelString masks the value of every secret key in docker's "k=v,k=v" label string.
func redactLabelString(labels string) string {
	if labels == "" {
		return labels
	}
	pairs := strings.Split(labels, ",")
	for i, pair := range pairs {
		if eq := strings.IndexByte(pair, '='); eq >= 0 && protocol.IsSecretKey(pair[:eq]) {
			pairs[i] = pair[:eq+1] + "***"
		}
	}
	return strings.Join(pairs, ",")
}

// parseJSONMemberObject is the runner's answer when it is a JSON object whose member is an array
// (disk usage's "types", volume sizes' "volumes"); any other shape is the runner's failure, as Java's
// DockerRedaction.diskUsage / volumeSizes refused it.
func parseJSONMemberObject(body *string, member string) (any, error) {
	text := ""
	if body != nil {
		text = strings.TrimSpace(*body)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(text), &obj); err != nil || obj == nil {
		return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned no JSON object with a "+member+" array")
	}
	if _, ok := obj[member].([]any); !ok {
		return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned no JSON object with a "+member+" array")
	}
	return redactValue(obj), nil
}

// --- Handlers ---

func (s *Server) handleTargetDockerContainers(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.runTargetDocker(r, tid, nil, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONLinesRedacted(res.Body)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerInspectContainer(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	name := r.PathValue("name")
	res, err := s.runTargetDocker(r, tid, nil, "INSPECT_CONTAINER", &name, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONObjectRedacted(res.Body)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerContainerLogs(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	name := r.PathValue("name")
	var tail *int
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n <= 0 {
			syserr.WriteError(w, syserr.BadRequest("tail must be a positive integer"))
			return
		}
		tail = &n
	}
	var since *string
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		since = &raw
	}
	res, err := s.runTargetDocker(r, tid, nil, "LOGS", &name, tail, since, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	writePlainLog(w, res.Body, res.Truncated)
}

func (s *Server) handleTargetDockerContainerExec(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	var body struct {
		Argv           []string `json:"argv"`
		TimeoutSeconds *int     `json:"timeoutSeconds"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if len(body.Argv) == 0 {
		syserr.WriteError(w, syserr.BadRequest("An exec needs an argv of at least one string"))
		return
	}
	if body.TimeoutSeconds != nil && *body.TimeoutSeconds <= 0 {
		syserr.WriteError(w, syserr.BadRequest("timeoutSeconds is positive"))
		return
	}
	name := r.PathValue("name")
	res, err := s.runTargetDocker(r, tid, nil, "EXEC", &name, nil, nil, body.Argv, body.TimeoutSeconds)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	exitCode := -1
	if res.ExitCode != nil {
		exitCode = *res.ExitCode
	}
	stdout := ""
	if res.Body != nil {
		stdout = *res.Body
	}
	stderr := ""
	if res.Stderr != nil {
		stderr = *res.Stderr
	}
	syserr.WriteJSON(w, http.StatusOK, map[string]any{
		"exitCode":  exitCode,
		"stdout":    stdout,
		"stderr":    stderr,
		"truncated": res.Truncated,
	})
}

func (s *Server) handleTargetDockerContainerStop(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	name := r.PathValue("name")
	res, err := s.runTargetDocker(r, tid, nil, "STOP", &name, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	out := ""
	if res.Body != nil {
		out = strings.TrimSpace(*res.Body)
	}
	syserr.WriteJSON(w, http.StatusOK, map[string]string{"name": name, "output": out})
}

func (s *Server) handleTargetDockerContainerRemove(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	name := r.PathValue("name")
	res, err := s.runTargetDocker(r, tid, nil, "REMOVE", &name, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	out := ""
	if res.Body != nil {
		out = strings.TrimSpace(*res.Body)
	}
	syserr.WriteJSON(w, http.StatusOK, map[string]string{"name": name, "output": out})
}

func (s *Server) handleTargetDockerVolumes(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.runTargetDocker(r, tid, nil, "LIST_VOLUMES", nil, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONLinesRedacted(res.Body)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerInspectVolume(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	name := r.PathValue("name")
	res, err := s.runTargetDocker(r, tid, nil, "INSPECT_VOLUME", &name, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONObjectRedacted(res.Body)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerDiskUsage(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.runTargetDocker(r, tid, nil, "DISK_USAGE", nil, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONMemberObject(res.Body, "types")
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerVolumeSizes(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.runTargetDocker(r, tid, nil, "VOLUME_SIZES", nil, nil, nil, nil, nil)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	doc, err := parseJSONMemberObject(res.Body, "volumes")
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, doc)
}

func (s *Server) handleTargetDockerAudit(w http.ResponseWriter, r *http.Request) {
	tid, err := s.resolveTargetID(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, perr := strconv.Atoi(raw); perr == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.deps.Targets.ListAudit(r.Context(), &tid, nil, limit)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}
