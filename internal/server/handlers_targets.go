package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

func (s *Server) handleListTargets(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Targets.ListTargets(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

// handleRunnerImagePins answers the runner image tags every target is held to or last ran, and the
// service pin (qits-4786): what the registry gc keeps.
func (s *Server) handleRunnerImagePins(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.RunnerImagePins(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleGetTarget(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.GetTargetView(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleCreateTarget(w http.ResponseWriter, r *http.Request) {
	var in targets.CreateTargetInput
	if err := decodeJSON(r, &in); err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.deps.Targets.CreateTarget(r.Context(), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusCreated, res)
}

func (s *Server) handlePatchTarget(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if len(raw) == 0 {
		syserr.WriteError(w, syserr.BadRequest("Nothing to change: give at least one field"))
		return
	}
	in := targets.PatchTargetInput{}
	if b, ok := raw["name"]; ok && string(b) != "null" {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			syserr.WriteError(w, syserr.BadRequest("A target's name is a text, not "+string(b)))
			return
		}
		in.Name = &v
	}
	if b, ok := raw["description"]; ok {
		in.HasDescription = true
		if string(b) != "null" {
			var v string
			if err := json.Unmarshal(b, &v); err != nil {
				syserr.WriteError(w, syserr.BadRequest("invalid description"))
				return
			}
			in.Description = &v
		}
	}
	if b, ok := raw["reservations"]; ok && string(b) != "null" {
		var res targets.ReservationsInput
		if err := json.Unmarshal(b, &res); err != nil {
			syserr.WriteError(w, syserr.BadRequest("invalid reservations"))
			return
		}
		in.Reservations = &res
	}
	if b, ok := raw["maximums"]; ok && string(b) != "null" {
		var mRaw map[string]json.RawMessage
		if err := json.Unmarshal(b, &mRaw); err != nil {
			syserr.WriteError(w, syserr.BadRequest("invalid maximums"))
			return
		}
		in.HasMaximums = true
		in.Maximums = map[targets.SlotType]*int{}
		for k, vb := range mRaw {
			st, valid := targets.ParseSlotType(k)
			if !valid || !st.CountsSlots() {
				continue
			}
			if string(vb) == "null" {
				in.Maximums[st] = nil
			} else {
				var n int
				if err := json.Unmarshal(vb, &n); err != nil {
					syserr.WriteError(w, syserr.BadRequest("invalid maximum value"))
					return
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
				syserr.WriteError(w, syserr.BadRequest("invalid nodeMemoryReserve"))
				return
			}
			if strings.TrimSpace(str) != "" {
				bytesVal, valid := targets.ParseDockerSize(str)
				if !valid {
					syserr.WriteError(w, syserr.BadRequest("nodeMemoryReserve is not a docker size: "+str))
					return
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
				syserr.WriteError(w, syserr.BadRequest("invalid nodeMemoryReserveBytes"))
				return
			}
			in.NodeMemoryReserveBytes = &v
		}
	}
	if b, ok := raw["slots"]; ok {
		in.HasSlots = true
		if string(b) != "null" {
			var v int
			if err := json.Unmarshal(b, &v); err != nil {
				syserr.WriteError(w, syserr.BadRequest("invalid slots"))
				return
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
				syserr.WriteError(w, syserr.BadRequest("invalid releaseMemory"))
				return
			}
			in.ReleaseMemory = &v
		}
	}

	if b, ok := raw["hostCleanup"]; ok && string(b) != "null" {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			syserr.WriteError(w, syserr.BadRequest("A target's hostCleanup is OWN or NODE, not "+string(b)))
			return
		}
		in.HostCleanup = &v
	}
	v, err := s.deps.Targets.PatchTarget(r.Context(), r.PathValue("id"), in)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteTarget(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Targets.DeleteTarget(r.Context(), r.PathValue("id")); err != nil {
		syserr.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) handleTargetsCapacity(w http.ResponseWriter, r *http.Request) {
	rawType := strings.TrimSpace(r.URL.Query().Get("slotType"))
	if rawType == "" {
		syserr.WriteError(w, syserr.BadRequest("slotType query parameter is required"))
		return
	}
	st, ok := targets.ParseSlotType(rawType)
	if !ok {
		syserr.WriteError(w, syserr.BadRequest("unknown slotType: "+rawType))
		return
	}
	if !st.OnTarget() {
		syserr.WriteError(w, syserr.BadRequest("an "+string(st)+" lease runs on its holder's machine; no target has capacity for it"))
		return
	}
	capView, err := s.deps.Targets.Capacity(r.Context(), st)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, capView)
}

func (s *Server) handleTargetsUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.deps.Targets.TargetsUsage(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, u)
}

func (s *Server) handleWarmImages(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Targets.ListWarmImages(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleRotateRegistrationToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slots *int `json:"slots"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.deps.Targets.RotateRegistrationToken(r.Context(), r.PathValue("id"), body.Slots)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, res)
}

func (s *Server) handleRegisterTarget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Capabilities map[string]any `json:"capabilities"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.deps.Targets.RegisterTarget(r.Context(), r.PathValue("id"), callerSubject(r), body.Capabilities)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, res)
}

func (s *Server) handleRegistrationCheck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subject string `json:"subject"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	res, err := s.deps.Targets.CheckRegistrationToken(r.Context(), r.PathValue("id"), body.Subject)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, res)
}

func (s *Server) handleGreenlightTarget(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.GreenlightTarget(r.Context(), r.PathValue("id"), callerSubject(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleGetTargetHealth(w http.ResponseWriter, r *http.Request) {
	h, err := s.deps.Targets.GetTargetHealth(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, h)
}

func (s *Server) handleTriggerHealthCheck(w http.ResponseWriter, r *http.Request) {
	res, err := s.deps.Targets.TriggerHealthCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleLoginCheck(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Targets.ProbeLogin(r.Context(), r.PathValue("id")); err != nil {
		syserr.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleResetNodeMirror(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mirror string `json:"mirror"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.ResetNodeMirror(r.Context(), r.PathValue("id"), body.Mirror)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

func (s *Server) handleRecalculateSlots(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.RecalculateTarget(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// --- Target Sign-Ins ---

func (s *Server) handleStartSignIn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Harness string `json:"harness"`
		Renew   bool   `json:"renew"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	h := strings.ToLower(strings.TrimSpace(body.Harness))
	if h != "claude" && h != "kimi" {
		syserr.WriteError(w, syserr.BadRequest("harness must be claude or kimi"))
		return
	}
	if _, err := s.deps.Targets.GetTargetView(r.Context(), r.PathValue("id")); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if err := s.deps.Targets.RequireWorkspaceImage(); err != nil {
		syserr.WriteError(w, err)
		return
	}
	v, err := s.deps.Targets.SignInManager().Start(r.PathValue("id"), h, body.Renew)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

func (s *Server) handleGetSignIn(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.SignInManager().Get(r.PathValue("id"), r.PathValue("signInId"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleSignInCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if strings.TrimSpace(body.Code) == "" {
		syserr.WriteError(w, syserr.BadRequest("code is required"))
		return
	}
	v, err := s.deps.Targets.SignInManager().SubmitCode(r.PathValue("id"), r.PathValue("signInId"), body.Code)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

func (s *Server) handleCancelSignIn(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.SignInManager().Cancel(r.PathValue("id"), r.PathValue("signInId"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusAccepted, v)
}

// --- Target runner image (qits-4294) ---

type setTargetRunnerImageRequest struct {
	RunnerImage *string `json:"runnerImage"`
}

// handleSetTargetRunnerImage pins one target's runner to its own image: PUT {"runnerImage": "<ref>"}.
func (s *Server) handleSetTargetRunnerImage(w http.ResponseWriter, r *http.Request) {
	var req setTargetRunnerImageRequest
	if err := decodeJSON(r, &req); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if req.RunnerImage == nil {
		syserr.WriteError(w, syserr.BadRequest("A runner image is set with {\"runnerImage\": \"<registry>/qits/qits-system-runner:<tag> or <registry>/qits/qits-system-runner-go:<tag>\"}; DELETE clears it"))
		return
	}
	v, err := s.deps.Targets.SetRunnerImage(r.Context(), r.PathValue("id"), *req.RunnerImage, callerOperator(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}

// handleClearTargetRunnerImage drops one target's own runner image: it follows the service pin again.
func (s *Server) handleClearTargetRunnerImage(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Targets.ClearRunnerImage(r.Context(), r.PathValue("id"), callerOperator(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, v)
}
