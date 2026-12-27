package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

func (s *Server) handleListTargets(ctx context.Context, call apigen.ListTargetsCall) (none apigen.ListTargetsAnswer, _ error) {
	rows, err := s.deps.Targets.ListTargets(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListTargets200(rows), nil
}

// handleRunnerImagePins answers the runner image tags every target is held to or last ran, and the
// service pin (qits-4786): what the registry gc keeps.
func (s *Server) handleRunnerImagePins(ctx context.Context, call apigen.ListRunnerImagePinsCall) (none apigen.ListRunnerImagePinsAnswer, _ error) {
	v, err := s.deps.Targets.RunnerImagePins(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListRunnerImagePins200(v), nil
}

// handleImagesInUse answers the images of the platform's registry that containers on the targets use
// (qits-5448), or 503 when a target that should say cannot.
func (s *Server) handleImagesInUse(ctx context.Context, call apigen.ListImagesInUseCall) (none apigen.ListImagesInUseAnswer, _ error) {
	v, err := s.deps.Targets.ImagesInUse(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListImagesInUse200(v), nil
}

func (s *Server) handleGetTarget(ctx context.Context, call apigen.GetTargetCall) (none apigen.GetTargetAnswer, _ error) {
	v, err := s.deps.Targets.GetTargetView(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.GetTarget200(v), nil
}

func (s *Server) handleCreateTarget(ctx context.Context, call apigen.CreateTargetCall) (none apigen.CreateTargetAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	in := targets.CreateTargetInput{Name: body.Name, Description: body.Description, Slots: intPtr(body.Slots)}
	if r := body.Reservations; r != nil {
		in.Reservations = &targets.ReservationsInput{Workspace: intPtr(r.Workspace), Desk: intPtr(r.Desk)}
	}
	res, err := s.deps.Targets.CreateTarget(ctx, in)
	if err != nil {
		return none, err
	}
	return apigen.CreateTarget201(res), nil
}

func (s *Server) handlePatchTarget(ctx context.Context, call apigen.PatchTargetCall) (none apigen.PatchTargetAnswer, _ error) {
	given, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	raw, err := member[map[string]json.RawMessage](given, "", "")
	if err != nil {
		return none, err
	}
	if len(raw) == 0 {
		return none, syserr.BadRequest("Nothing to change: give at least one field")
	}
	in := targets.PatchTargetInput{}
	if b, ok := raw["name"]; ok && string(b) != "null" {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return none, syserr.BadRequest("A target's name is a text, not " + string(b))
		}
		in.Name = &v
	}
	if b, ok := raw["description"]; ok {
		in.HasDescription = true
		if string(b) != "null" {
			var v string
			if err := json.Unmarshal(b, &v); err != nil {
				return none, syserr.BadRequest("invalid description")
			}
			in.Description = &v
		}
	}
	if b, ok := raw["reservations"]; ok && string(b) != "null" {
		var res targets.ReservationsInput
		if err := json.Unmarshal(b, &res); err != nil {
			return none, syserr.BadRequest("invalid reservations")
		}
		in.Reservations = &res
	}
	if b, ok := raw["maximums"]; ok && string(b) != "null" {
		var mRaw map[string]json.RawMessage
		if err := json.Unmarshal(b, &mRaw); err != nil {
			return none, syserr.BadRequest("invalid maximums")
		}
		in.HasMaximums = true
		in.Maximums = map[targets.SlotType]*int{}
		for k, vb := range mRaw {
			st, valid := targets.ParsePool(k)
			if !valid {
				continue
			}
			if string(vb) == "null" {
				in.Maximums[st] = nil
			} else {
				var n int
				if err := json.Unmarshal(vb, &n); err != nil {
					return none, syserr.BadRequest("invalid maximum value")
				}
				in.Maximums[st] = &n
			}
		}
	}
	if b, ok := raw["nodeMemoryReserve"]; ok {
		in.HasNodeMemoryReserve = true
		if string(b) != "null" {
			var str string
			if err := json.Unmarshal(b, &str); err != nil {
				return none, syserr.BadRequest("invalid nodeMemoryReserve")
			}
			if strings.TrimSpace(str) != "" {
				bytesVal, valid := targets.ParseDockerSize(str)
				if !valid {
					return none, syserr.BadRequest("nodeMemoryReserve is not a docker size: " + str)
				}
				in.NodeMemoryReserveBytes = &bytesVal
			}
		}
	}
	if b, ok := raw["nodeMemoryReserveBytes"]; ok {
		in.HasNodeMemoryReserve = true
		if string(b) != "null" {
			var v int64
			if err := json.Unmarshal(b, &v); err != nil {
				return none, syserr.BadRequest("invalid nodeMemoryReserveBytes")
			}
			in.NodeMemoryReserveBytes = &v
		}
	}
	if b, ok := raw["slots"]; ok {
		in.HasSlots = true
		if string(b) != "null" {
			var v int
			if err := json.Unmarshal(b, &v); err != nil {
				return none, syserr.BadRequest("invalid slots")
			}
			in.Slots = &v
		}
	}
	if b, ok := raw["gitMirror"]; ok && string(b) != "null" {
		var v bool
		if err := json.Unmarshal(b, &v); err == nil {
			in.GitMirror = &v
		}
	}
	if b, ok := raw["artifactsMirror"]; ok && string(b) != "null" {
		var v bool
		if err := json.Unmarshal(b, &v); err == nil {
			in.ArtifactsMirror = &v
		}
	}
	if b, ok := raw["imageMirror"]; ok && string(b) != "null" {
		var v bool
		if err := json.Unmarshal(b, &v); err == nil {
			in.ImageMirror = &v
		}
	}
	if b, ok := raw["releaseMemory"]; ok {
		in.HasReleaseMemory = true
		if string(b) != "null" {
			var v int
			if err := json.Unmarshal(b, &v); err != nil {
				return none, syserr.BadRequest("invalid releaseMemory")
			}
			in.ReleaseMemory = &v
		}
	}

	if b, ok := raw["hostCleanup"]; ok && string(b) != "null" {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return none, syserr.BadRequest("A target's hostCleanup is OWN or NODE, not " + string(b))
		}
		in.HostCleanup = &v
	}
	v, err := s.deps.Targets.PatchTarget(ctx, call.ID(), in)
	if err != nil {
		return none, err
	}
	return apigen.PatchTarget200(v), nil
}

func (s *Server) handleDeleteTarget(ctx context.Context, call apigen.DeleteTargetCall) (none apigen.DeleteTargetAnswer, _ error) {
	if err := s.deps.Targets.DeleteTarget(ctx, call.ID()); err != nil {
		return none, err
	}
	return apigen.DeleteTarget204(), nil
}

// GetTargetInstallScript is the shell script a new target runs.
func (s *Server) GetTargetInstallScript(w http.ResponseWriter, r *http.Request) {
	// A runner's own registration token gets its target's effective pin (qits-4294).
	script, err := s.deps.Targets.InstallScriptFor(r.Context(), callerSubject(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *Server) handleTargetsCapacity(ctx context.Context, call apigen.GetTargetCapacityCall) (none apigen.GetTargetCapacityAnswer, _ error) {
	rawType := strings.TrimSpace(call.SlotType())
	if rawType == "" {
		return none, syserr.BadRequest("slotType query parameter is required")
	}
	st, ok := targets.ParseSlotType(rawType)
	if !ok {
		return none, syserr.BadRequest("unknown slotType: " + rawType)
	}
	capView, err := s.deps.Targets.Capacity(ctx, st)
	if err != nil {
		return none, err
	}
	return apigen.GetTargetCapacity200(capView), nil
}

func (s *Server) handleTargetsUsage(ctx context.Context, call apigen.GetTargetsUsageCall) (none apigen.GetTargetsUsageAnswer, _ error) {
	u, err := s.deps.Targets.TargetsUsage(ctx)
	if err != nil {
		return none, err
	}
	return apigen.GetTargetsUsage200(u), nil
}

func (s *Server) handleTargetDiskHistory(ctx context.Context, call apigen.GetTargetDiskHistoryCall) (none apigen.GetTargetDiskHistoryAnswer, _ error) {
	back := 24 * time.Hour
	hours, err := call.Hours()
	if err != nil || (hours != nil && (*hours < 1 || time.Duration(*hours)*time.Hour > targets.DiskHistoryKeep)) {
		return none, syserr.BadRequest(fmt.Sprintf("hours is a whole number from 1 to %d", int(targets.DiskHistoryKeep.Hours())))
	}
	if hours != nil {
		back = time.Duration(*hours) * time.Hour
	}
	h, err := s.deps.Targets.DiskHistory(ctx, call.ID(), time.Now().Add(-back))
	if err != nil {
		return none, err
	}
	return apigen.GetTargetDiskHistory200(h), nil
}

func (s *Server) handleWarmImages(ctx context.Context, call apigen.ListWarmImagesCall) (none apigen.ListWarmImagesAnswer, _ error) {
	rows, err := s.deps.Targets.ListWarmImages(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListWarmImages200(rows), nil
}

func (s *Server) handleRotateRegistrationToken(ctx context.Context, call apigen.RotateTargetRegistrationTokenCall) (none apigen.RotateTargetRegistrationTokenAnswer, _ error) {
	body, err := optionalBodyOf(call.Body)
	if err != nil {
		return none, err
	}
	res, err := s.deps.Targets.RotateRegistrationToken(ctx, call.ID(), intPtr(body.Slots))
	if err != nil {
		return none, err
	}
	return apigen.RotateTargetRegistrationToken200(res), nil
}

func (s *Server) handleRegisterTarget(ctx context.Context, call apigen.RegisterTargetCall) (none apigen.RegisterTargetAnswer, _ error) {
	r := requestOf(ctx)
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	capabilities, err := member[map[string]any](body.Capabilities, "", "capabilities")
	if err != nil {
		return none, err
	}
	res, err := s.deps.Targets.RegisterTarget(ctx, call.ID(), callerSubject(r), capabilities)
	if err != nil {
		return none, err
	}
	return apigen.RegisterTarget200(res), nil
}

func (s *Server) handleRegistrationCheck(ctx context.Context, call apigen.CheckTargetRegistrationCall) (none apigen.CheckTargetRegistrationAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	res, err := s.deps.Targets.CheckRegistrationToken(ctx, call.ID(), body.Subject)
	if err != nil {
		return none, err
	}
	return apigen.CheckTargetRegistration200(res), nil
}

func (s *Server) handleGreenlightTarget(ctx context.Context, call apigen.GreenlightTargetCall) (none apigen.GreenlightTargetAnswer, _ error) {
	r := requestOf(ctx)
	v, err := s.deps.Targets.GreenlightTarget(ctx, call.ID(), callerSubject(r))
	if err != nil {
		return none, err
	}
	return apigen.GreenlightTarget200(v), nil
}

func (s *Server) handleGetTargetHealth(ctx context.Context, call apigen.GetTargetHealthCall) (none apigen.GetTargetHealthAnswer, _ error) {
	h, err := s.deps.Targets.GetTargetHealth(ctx, call.ID())
	if err != nil {
		return none, err
	}
	raw, err := json.Marshal(h)
	return apigen.GetTargetHealth200(raw), err
}

func (s *Server) handleTriggerHealthCheck(ctx context.Context, call apigen.RequestTargetHealthCheckCall) (none apigen.RequestTargetHealthCheckAnswer, _ error) {
	res, err := s.deps.Targets.TriggerHealthCheck(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.RequestTargetHealthCheck202(res), nil
}

func (s *Server) handleLoginCheck(ctx context.Context, call apigen.RequestTargetLoginCheckCall) (none apigen.RequestTargetLoginCheckAnswer, _ error) {
	if err := s.deps.Targets.ProbeLogin(ctx, call.ID()); err != nil {
		return none, err
	}
	return apigen.RequestTargetLoginCheck202(), nil
}

func (s *Server) handleResetNodeMirror(ctx context.Context, call apigen.ResetTargetNodeMirrorCall) (none apigen.ResetTargetNodeMirrorAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	mirror, err := member[string](body.Mirror, "", "mirror")
	if err != nil {
		return none, err
	}
	v, err := s.deps.Targets.ResetNodeMirror(ctx, call.ID(), mirror)
	if err != nil {
		return none, err
	}
	return apigen.ResetTargetNodeMirror202(v), nil
}

func (s *Server) handleRecalculateSlots(ctx context.Context, call apigen.RecalculateTargetSlotsCall) (none apigen.RecalculateTargetSlotsAnswer, _ error) {
	v, err := s.deps.Targets.RecalculateTarget(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.RecalculateTargetSlots200(v), nil
}

// --- Target Sign-Ins ---

func (s *Server) handleStartSignIn(ctx context.Context, call apigen.StartTargetSignInCall) (none apigen.StartTargetSignInAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	h := strings.ToLower(strings.TrimSpace(body.Harness))
	if h != "claude" && h != "kimi" && h != "agy" {
		return none, syserr.BadRequest("harness must be claude, kimi or agy")
	}
	if _, err := s.deps.Targets.GetTargetView(ctx, call.ID()); err != nil {
		return none, err
	}
	if err := s.deps.Targets.RequireWorkspaceImage(); err != nil {
		return none, err
	}
	v, err := s.deps.Targets.SignInManager().Start(call.ID(), h, orZero(body.Renew))
	if err != nil {
		return none, err
	}
	return apigen.StartTargetSignIn202(signInView(v)), nil
}

func (s *Server) handleGetSignIn(ctx context.Context, call apigen.GetTargetSignInCall) (none apigen.GetTargetSignInAnswer, _ error) {
	v, err := s.deps.Targets.SignInManager().Get(call.ID(), call.SignInID())
	if err != nil {
		return none, err
	}
	return apigen.GetTargetSignIn200(signInView(v)), nil
}

func (s *Server) handleSignInCode(ctx context.Context, call apigen.SubmitTargetSignInCodeCall) (none apigen.SubmitTargetSignInCodeAnswer, _ error) {
	body, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	if strings.TrimSpace(body.Code) == "" {
		return none, syserr.BadRequest("code is required")
	}
	v, err := s.deps.Targets.SignInManager().SubmitCode(call.ID(), call.SignInID(), body.Code)
	if err != nil {
		return none, err
	}
	return apigen.SubmitTargetSignInCode202(signInView(v)), nil
}

func (s *Server) handleCancelSignIn(ctx context.Context, call apigen.CancelTargetSignInCall) (none apigen.CancelTargetSignInAnswer, _ error) {
	v, err := s.deps.Targets.SignInManager().Cancel(call.ID(), call.SignInID())
	if err != nil {
		return none, err
	}
	return apigen.CancelTargetSignIn202(signInView(v)), nil
}

func signInView(v *runner.SignInView) apigen.TargetSignIn {
	return apigen.TargetSignIn{SignInID: v.SignInID, Harness: v.Harness, State: v.State, URL: v.URL, UserCode: v.UserCode, Detail: v.Detail,
		StartedAt: v.StartedAt, UpdatedAt: v.UpdatedAt}
}

// --- Target runner image (qits-4294) ---

// handleSetTargetRunnerImage pins one target's runner to its own image: PUT {"runnerImage": "<ref>"}.
func (s *Server) handleSetTargetRunnerImage(ctx context.Context, call apigen.SetTargetRunnerImageCall) (none apigen.SetTargetRunnerImageAnswer, _ error) {
	r := requestOf(ctx)
	req, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	if req.RunnerImage == nil {
		return none, syserr.BadRequest("A runner image is set with {\"runnerImage\": \"<registry>/qits/qits-system-runner-go:<tag>\"}; DELETE clears it")
	}
	v, err := s.deps.Targets.SetRunnerImage(ctx, call.ID(), *req.RunnerImage, callerOperator(r))
	if err != nil {
		return none, err
	}
	return apigen.SetTargetRunnerImage200(v), nil
}

// handleClearTargetRunnerImage drops one target's own runner image: it follows the service pin again.
func (s *Server) handleClearTargetRunnerImage(ctx context.Context, call apigen.ClearTargetRunnerImageCall) (none apigen.ClearTargetRunnerImageAnswer, _ error) {
	r := requestOf(ctx)
	v, err := s.deps.Targets.ClearRunnerImage(ctx, call.ID(), callerOperator(r))
	if err != nil {
		return none, err
	}
	return apigen.ClearTargetRunnerImage200(v), nil
}

// --- Target node mirror image (qits-5049) ---

// handleSetTargetMirrorImage pins one target's node mirror to its own image: PUT {"nodeMirrorImage": "<ref>"}.
func (s *Server) handleSetTargetMirrorImage(ctx context.Context, call apigen.SetTargetMirrorImageCall) (none apigen.SetTargetMirrorImageAnswer, _ error) {
	r := requestOf(ctx)
	req, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	if req.NodeMirrorImage == nil {
		return none, syserr.BadRequest("A node mirror image is set with {\"nodeMirrorImage\": \"<registry>/qits/qits-mirror-node-go:<tag>\"} or a tag of <registry>/qits/qits-mirror-node; DELETE clears it")
	}
	v, err := s.deps.Targets.SetMirrorImage(ctx, call.ID(), *req.NodeMirrorImage, callerOperator(r))
	if err != nil {
		return none, err
	}
	return apigen.SetTargetMirrorImage200(v), nil
}

// handleClearTargetMirrorImage drops one target's own node mirror image: it follows the service pin again.
func (s *Server) handleClearTargetMirrorImage(ctx context.Context, call apigen.ClearTargetMirrorImageCall) (none apigen.ClearTargetMirrorImageAnswer, _ error) {
	r := requestOf(ctx)
	v, err := s.deps.Targets.ClearMirrorImage(ctx, call.ID(), callerOperator(r))
	if err != nil {
		return none, err
	}
	return apigen.ClearTargetMirrorImage200(v), nil
}
