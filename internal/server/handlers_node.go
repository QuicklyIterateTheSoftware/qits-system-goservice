package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// What an admin may ask of a target's machine itself (nodes-15): a fixed mode of the runner's helper, no commands.

func (s *Server) handleUseOff(ctx context.Context, call apigen.TakeTargetUsesAwayCall) (none apigen.TakeTargetUsesAwayAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	off, err := askNode[apigen.TargetUseOff](ctx, s, call.ID(), protocol.DockerRequest{Op: protocol.DockerOpUseOff}, body.Reason)
	if err != nil {
		return none, err
	}
	return apigen.TakeTargetUsesAway200(off), nil
}

// askNode has two rows in the audit: who asked and why before the machine is asked, and then what became of it. The caller may be cut off by what it
// asks for, so nothing here ends with the call. An answer that comes too late for the caller is a third row.
func askNode[A any](ctx context.Context, s *Server, id string, req protocol.DockerRequest, reason string) (answer A, _ error) {
	r := requestOf(ctx)
	r = r.WithContext(context.WithoutCancel(r.Context()))
	if strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 200 || strings.ContainsFunc(reason, unicode.IsControl) {
		return answer, syserr.BadRequest("reason is one line of 1 to 200 characters")
	}
	target, err := s.resolveTarget(r, id)
	if err != nil {
		return answer, err
	}
	session := s.deps.Targets.Registry().Serving(target.ID)
	if session == nil {
		return answer, syserr.Conflict(syserr.TargetOffline, target.Name+" is not connected")
	}
	if knows, _ := session.Capabilities[protocol.CapabilityNodeModes].(bool); !knows {
		return answer, syserr.Conflict(syserr.RunnerTooOld, "the runner on "+target.Name+" is too old for this")
	}
	req.Asked = map[string]any{"reason": reason}
	caller := callerOperator(r)
	audit := func(outcome, detail string) error {
		return s.deps.Targets.InsertAudit(r.Context(), caller.Actor, caller.Roles, &target.ID, nil, "DOCKER_"+req.Op, nil, req.Asked, outcome, detail)
	}
	if err := audit("ASKED", ""); err != nil {
		return answer, fmt.Errorf("%s is not asked without its row in the audit: %w", req.Op, err)
	}
	req.Late = func(res protocol.DockerResult) {
		if err := audit(res.Status, strings.TrimSpace("answered after the door had given up. "+dockerDetail(res))); err != nil {
			s.deps.Log.Warn("a late answer is not in the audit", "op", req.Op, "target", target.Name, "status", res.Status, "error", err)
		}
	}
	res, err := s.runTargetDockerRequest(r, target.ID, nil, req, func(res protocol.DockerResult) error {
		if res.Status == "REFUSED" {
			return syserr.Conflict(syserr.NodeRefused, dockerDetail(res))
		}
		return mapDockerStatus(res)
	})
	if err != nil {
		return answer, err
	}
	if res.Body == nil || json.Unmarshal([]byte(*res.Body), &answer) != nil {
		return answer, syserr.BadGateway(syserr.DockerFailed, "the runner on "+target.Name+" answered "+req.Op+" with no JSON")
	}
	return answer, nil
}
