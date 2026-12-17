package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.deps.Reads.Overview(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, ov)
}

func (s *Server) handleNodeContainers(w http.ResponseWriter, r *http.Request) {
	all := strings.EqualFold(r.URL.Query().Get("all"), "true")
	rows, err := s.deps.Reads.Containers(r.Context(), r.PathValue("id"), all)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleNodeContainer(w http.ResponseWriter, r *http.Request) {
	detail, err := s.deps.Reads.Container(r.Context(), r.PathValue("id"), r.PathValue("cid"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, detail)
}

func (s *Server) handleNodeContainerLogs(w http.ResponseWriter, r *http.Request) {
	tail := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			syserr.WriteError(w, syserr.BadRequest("tail must be an integer"))
			return
		}
		tail = n
	}
	chunk, err := s.deps.Reads.Logs(r.Context(), r.PathValue("id"), r.PathValue("cid"), tail)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, chunk)
}

func (s *Server) handleNodeImages(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Images(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleNodeVolumes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Volumes(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleNodeNetworks(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Networks(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleSwarmNodes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Nodes(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleSwarmNode(w http.ResponseWriter, r *http.Request) {
	row, err := s.deps.Reads.Node(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, row)
}

func (s *Server) handleSwarmNodeTasks(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.NodeTasks(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleSwarmServices(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Services(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleSwarmService(w http.ResponseWriter, r *http.Request) {
	row, err := s.deps.Reads.Service(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, row)
}

func (s *Server) handleSwarmConfigs(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Configs(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) handleSwarmConfig(w http.ResponseWriter, r *http.Request) {
	row, err := s.deps.Reads.Config(r.Context(), r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, row)
}

func (s *Server) handleSwarmSecrets(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Reads.Secrets(r.Context())
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	syserr.WriteJSON(w, http.StatusOK, rows)
}

// --- Terminals ---

func (s *Server) handleListTerminals(w http.ResponseWriter, r *http.Request) {
	syserr.WriteJSON(w, http.StatusOK, s.deps.Terminals.List())
}

func (s *Server) handleTerminalGetOrWS(w http.ResponseWriter, r *http.Request) {
	if isWebSocketRequest(r) {
		// Terminal WebSocket takes operator roles only (never qits:system or qits:agent).
		if !s.hasAnyRole(r, rolesOperator) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if s.deps.TerminalSocket == nil {
			http.Error(w, "terminal socket unavailable", http.StatusServiceUnavailable)
			return
		}
		s.deps.TerminalSocket.ServeHTTP(w, r)
		return
	}
	s.withRoles(rolesReadAll, s.handleGetTerminal)(w, r)
}

func (s *Server) handleGetTerminal(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, syserr.NotFound("no such terminal: "+r.PathValue("id")))
		return
	}
	sess, ok := s.deps.Terminals.Get(id)
	if !ok {
		syserr.WriteError(w, syserr.NotFound("no such terminal: "+r.PathValue("id")))
		return
	}
	syserr.WriteJSON(w, http.StatusOK, sess.View())
}

func (s *Server) handleOpenTerminal(w http.ResponseWriter, r *http.Request) {
	var req terminal.Request
	if err := decodeJSON(r, &req); err != nil {
		syserr.WriteError(w, err)
		return
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Kind))
	var launch terminal.Launch
	switch kind {
	case "GLANCES":
		launch = terminal.Launch{Kind: terminal.KindGlances}
	case "EXEC":
		if strings.TrimSpace(req.Container) == "" {
			syserr.WriteError(w, syserr.BadRequest("container is required for an EXEC terminal"))
			return
		}
		sh := strings.ToLower(strings.TrimSpace(req.Shell))
		if sh == "" {
			sh = "sh"
		}
		if sh != "bash" && sh != "sh" {
			syserr.WriteError(w, syserr.BadRequest("shell must be bash or sh, got: "+req.Shell))
			return
		}
		if err := dockercli.RequireContainerRef(req.Container); err != nil {
			syserr.WriteError(w, err)
			return
		}
		target, err := s.deps.Reads.RequireRunningContainer(r.Context(), req.Container)
		if err != nil {
			syserr.WriteError(w, err)
			return
		}
		launch = terminal.Launch{
			Kind:          terminal.KindExec,
			ContainerID:   target.ID,
			ContainerName: target.Name,
			Shell:         sh,
		}
	default:
		if kind == "" {
			syserr.WriteError(w, syserr.BadRequest("kind is required: GLANCES or EXEC"))
		} else {
			syserr.WriteError(w, syserr.BadRequest("kind must be GLANCES or EXEC, got: "+req.Kind))
		}
		return
	}

	created, err := s.deps.Terminals.Create(launch, callerSubject(r))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	status := http.StatusOK
	if created.Fresh {
		status = http.StatusCreated
	}
	syserr.WriteJSON(w, status, created.Session.View())
}

func (s *Server) handleCloseTerminal(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || !s.deps.Terminals.Terminate(id) {
		syserr.WriteError(w, syserr.NotFound("no such terminal: "+r.PathValue("id")))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
