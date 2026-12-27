package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const headerTruncated = "X-Qits-Truncated"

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
	} else if req.Asked != nil {
		args = req.Asked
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

func parseJSONLinesRedacted(body *string) (json.RawMessage, error) {
	text := ""
	if body != nil {
		text = strings.TrimSpace(*body)
	}
	if text == "" {
		return json.Marshal([]any{})
	}
	if strings.HasPrefix(text, "[") {
		var arr []any
		if err := json.Unmarshal([]byte(text), &arr); err != nil {
			return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned invalid JSON")
		}
		return json.Marshal(redactValue(arr))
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
	return json.Marshal(out)
}

func parseJSONObjectRedacted(body *string) (json.RawMessage, error) {
	text := ""
	if body != nil {
		text = strings.TrimSpace(*body)
	}
	if text == "" {
		return json.Marshal(map[string]any{})
	}
	var obj any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil, syserr.BadGateway(syserr.DockerFailed, "runner returned invalid JSON")
	}
	if arr, ok := obj.([]any); ok && len(arr) > 0 {
		return json.Marshal(redactValue(arr[0]))
	}
	return json.Marshal(redactValue(obj))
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
func parseJSONMemberObject(body *string, member string) (json.RawMessage, error) {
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
	return json.Marshal(redactValue(obj))
}

// --- Handlers ---

func (s *Server) handleTargetDockerContainers(ctx context.Context, call apigen.ListTargetContainersCall) (none apigen.ListTargetContainersAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONLinesRedacted(res.Body)
	if err != nil {
		return none, err
	}
	return apigen.ListTargetContainers200(doc), nil
}

func (s *Server) handleTargetDockerInspectContainer(ctx context.Context, call apigen.InspectTargetContainerCall) (none apigen.InspectTargetContainerAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	name := call.Name()
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "INSPECT_CONTAINER", &name, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONObjectRedacted(res.Body)
	if err != nil {
		return none, err
	}
	return apigen.InspectTargetContainer200(doc), nil
}

// TargetContainerLogs is a container's log as docker wrote it.
func (s *Server) TargetContainerLogs(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) handleTargetDockerContainerExec(ctx context.Context, call apigen.ExecInTargetContainerCall) (none apigen.ExecInTargetContainerAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	if len(body.Argv) == 0 {
		return none, syserr.BadRequest("An exec needs an argv of at least one string")
	}
	if body.TimeoutSeconds != nil && *body.TimeoutSeconds <= 0 {
		return none, syserr.BadRequest("timeoutSeconds is positive")
	}
	name := call.Name()
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "EXEC", &name, nil, nil, body.Argv, intPtr(body.TimeoutSeconds))
	if err != nil {
		return none, err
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
	return apigen.ExecInTargetContainer200(apigen.DockerExecResult{ExitCode: int32(exitCode), Stderr: stderr, Stdout: stdout, Truncated: res.Truncated}), nil
}

func (s *Server) handleTargetDockerContainerStop(ctx context.Context, call apigen.StopTargetContainerCall) (none apigen.StopTargetContainerAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	name := call.Name()
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "STOP", &name, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	out := ""
	if res.Body != nil {
		out = strings.TrimSpace(*res.Body)
	}
	return apigen.StopTargetContainer200(apigen.DockerDone{Name: name, Output: out}), nil
}

func (s *Server) handleTargetDockerContainerRemove(ctx context.Context, call apigen.RemoveTargetContainerCall) (none apigen.RemoveTargetContainerAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	name := call.Name()
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "REMOVE", &name, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	out := ""
	if res.Body != nil {
		out = strings.TrimSpace(*res.Body)
	}
	return apigen.RemoveTargetContainer200(apigen.DockerDone{Name: name, Output: out}), nil
}

func (s *Server) handleTargetDockerVolumes(ctx context.Context, call apigen.ListTargetVolumesCall) (none apigen.ListTargetVolumesAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "LIST_VOLUMES", nil, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONLinesRedacted(res.Body)
	if err != nil {
		return none, err
	}
	return apigen.ListTargetVolumes200(doc), nil
}

func (s *Server) handleTargetDockerInspectVolume(ctx context.Context, call apigen.InspectTargetVolumeCall) (none apigen.InspectTargetVolumeAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	name := call.Name()
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "INSPECT_VOLUME", &name, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONObjectRedacted(res.Body)
	if err != nil {
		return none, err
	}
	return apigen.InspectTargetVolume200(doc), nil
}

func (s *Server) handleTargetDockerDiskUsage(ctx context.Context, call apigen.TargetDiskUsageCall) (none apigen.TargetDiskUsageAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "DISK_USAGE", nil, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONMemberObject(res.Body, "types")
	if err != nil {
		return none, err
	}
	return apigen.TargetDiskUsage200(doc), nil
}

func (s *Server) handleTargetDockerVolumeSizes(ctx context.Context, call apigen.TargetVolumeSizesCall) (none apigen.TargetVolumeSizesAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	res, err := s.runTargetDocker(requestOf(ctx), tid, nil, "VOLUME_SIZES", nil, nil, nil, nil, nil)
	if err != nil {
		return none, err
	}
	doc, err := parseJSONMemberObject(res.Body, "volumes")
	if err != nil {
		return none, err
	}
	return apigen.TargetVolumeSizes200(doc), nil
}

func (s *Server) handleTargetDockerAudit(ctx context.Context, call apigen.TargetAuditCall) (none apigen.TargetAuditAnswer, _ error) {
	tid, err := s.resolveTargetID(requestOf(ctx), call.ID())
	if err != nil {
		return none, err
	}
	limit := 100
	if n, err := call.Limit(); err == nil && n != nil && *n > 0 { // any other limit is the default
		limit = int(*n)
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.deps.Targets.ListAudit(ctx, &tid, nil, limit)
	if err != nil {
		return none, err
	}
	return apigen.TargetAudit200(rows), nil
}
