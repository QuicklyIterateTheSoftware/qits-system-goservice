package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

func (s *Server) handleOverview(ctx context.Context, call apigen.GetOverviewCall) (none apigen.GetOverviewAnswer, _ error) {
	ov, err := s.deps.Reads.Overview(ctx)
	if err != nil {
		return none, err
	}
	return apigen.GetOverview200(ov), nil
}

func (s *Server) handleNodeContainers(ctx context.Context, call apigen.ListNodeContainersCall) (none apigen.ListNodeContainersAnswer, _ error) {
	// Only true counts, in any case: not a 1, and not one with spaces around it.
	all := strings.EqualFold(requestOf(ctx).URL.Query().Get("all"), "true")
	rows, err := s.deps.Reads.Containers(ctx, call.ID(), all)
	if err != nil {
		return none, err
	}
	return apigen.ListNodeContainers200(rows), nil
}

func (s *Server) handleNodeContainer(ctx context.Context, call apigen.GetNodeContainerCall) (none apigen.GetNodeContainerAnswer, _ error) {
	detail, err := s.deps.Reads.Container(ctx, call.ID(), call.Cid())
	if err != nil {
		return none, err
	}
	return apigen.GetNodeContainer200(detail), nil
}

func (s *Server) handleNodeContainerLogs(ctx context.Context, call apigen.GetContainerLogsCall) (none apigen.GetContainerLogsAnswer, _ error) {
	tail := 200
	n, err := call.Tail()
	if err != nil {
		return none, syserr.BadRequest("tail must be an integer")
	}
	if n != nil {
		tail = int(*n)
	}
	chunk, err := s.deps.Reads.Logs(ctx, call.ID(), call.Cid(), tail)
	if err != nil {
		return none, err
	}
	return apigen.GetContainerLogs200(chunk), nil
}

func (s *Server) handleNodeImages(ctx context.Context, call apigen.ListNodeImagesCall) (none apigen.ListNodeImagesAnswer, _ error) {
	rows, err := s.deps.Reads.Images(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.ListNodeImages200(rows), nil
}

func (s *Server) handleNodeVolumes(ctx context.Context, call apigen.ListNodeVolumesCall) (none apigen.ListNodeVolumesAnswer, _ error) {
	rows, err := s.deps.Reads.Volumes(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.ListNodeVolumes200(rows), nil
}

func (s *Server) handleNodeNetworks(ctx context.Context, call apigen.ListNodeNetworksCall) (none apigen.ListNodeNetworksAnswer, _ error) {
	rows, err := s.deps.Reads.Networks(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.ListNodeNetworks200(rows), nil
}

func (s *Server) handleSwarmNodes(ctx context.Context, call apigen.ListSwarmNodesCall) (none apigen.ListSwarmNodesAnswer, _ error) {
	rows, err := s.deps.Reads.Nodes(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListSwarmNodes200(rows), nil
}

func (s *Server) handleSwarmNode(ctx context.Context, call apigen.GetSwarmNodeCall) (none apigen.GetSwarmNodeAnswer, _ error) {
	row, err := s.deps.Reads.Node(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.GetSwarmNode200(row), nil
}

func (s *Server) handleSwarmNodeTasks(ctx context.Context, call apigen.ListSwarmNodeTasksCall) (none apigen.ListSwarmNodeTasksAnswer, _ error) {
	rows, err := s.deps.Reads.NodeTasks(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.ListSwarmNodeTasks200(rows), nil
}

func (s *Server) handleSwarmServices(ctx context.Context, call apigen.ListSwarmServicesCall) (none apigen.ListSwarmServicesAnswer, _ error) {
	rows, err := s.deps.Reads.Services(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListSwarmServices200(rows), nil
}

func (s *Server) handleSwarmService(ctx context.Context, call apigen.GetSwarmServiceCall) (none apigen.GetSwarmServiceAnswer, _ error) {
	row, err := s.deps.Reads.Service(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.GetSwarmService200(row), nil
}

func (s *Server) handleSwarmConfigs(ctx context.Context, call apigen.ListSwarmConfigsCall) (none apigen.ListSwarmConfigsAnswer, _ error) {
	rows, err := s.deps.Reads.Configs(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListSwarmConfigs200(rows), nil
}

func (s *Server) handleSwarmConfig(ctx context.Context, call apigen.GetSwarmConfigCall) (none apigen.GetSwarmConfigAnswer, _ error) {
	row, err := s.deps.Reads.Config(ctx, call.ID())
	if err != nil {
		return none, err
	}
	return apigen.GetSwarmConfig200(row), nil
}

func (s *Server) handleSwarmSecrets(ctx context.Context, call apigen.ListSwarmSecretsCall) (none apigen.ListSwarmSecretsAnswer, _ error) {
	rows, err := s.deps.Reads.Secrets(ctx)
	if err != nil {
		return none, err
	}
	return apigen.ListSwarmSecrets200(rows), nil
}

// --- Terminals ---

func (s *Server) handleListTerminals(ctx context.Context, call apigen.ListTerminalsCall) (none apigen.ListTerminalsAnswer, _ error) {
	return apigen.ListTerminals200(s.deps.Terminals.List()), nil
}

// refuseProtected is the 403 of an operator who is no person with the admin role, for a terminal in a
// container protected for this reason; nil when there is none.
func refuseProtected(r *http.Request, protection string) error {
	if protection == "" || !isOperator(r) || isAdminPerson(r) {
		return nil
	}
	return syserr.Forbidden("", "this container is protected because "+protection+
		"; only a person with the admin role can open a terminal in it")
}

// GetTerminal answers what a terminal is, and upgrades to its web socket.
func (s *Server) GetTerminal(w http.ResponseWriter, r *http.Request) {
	if isWebSocketRequest(r) {
		// Terminal WebSocket takes operator roles only (never qits:system or qits:agent).
		if !s.hasAnyRole(r, rolesOperator) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// Attaching replays the scrollback and lets the caller type, whoever opened the terminal.
		if id, err := uuid.Parse(r.PathValue("id")); err == nil && s.deps.Terminals != nil {
			if sess, ok := s.deps.Terminals.Get(id); ok {
				if err := refuseProtected(r, sess.Protection()); err != nil {
					syserr.WriteError(w, err)
					return
				}
			}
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

func (s *Server) handleOpenTerminal(ctx context.Context, call apigen.OpenTerminalCall) (none apigen.OpenTerminalAnswer, _ error) {
	req, err := bodyOf(call.Body)
	if err != nil {
		return none, err
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Kind))
	var launch terminal.Launch
	switch kind {
	case "GLANCES":
		launch = terminal.Launch{Kind: terminal.KindGlances}
	case "EXEC":
		if strings.TrimSpace(req.Container) == "" {
			return none, syserr.BadRequest("container is required for an EXEC terminal")
		}
		sh := strings.ToLower(strings.TrimSpace(req.Shell))
		if sh == "" {
			sh = "sh"
		}
		if sh != "bash" && sh != "sh" {
			return none, syserr.BadRequest("shell must be bash or sh, got: " + req.Shell)
		}
		if err := dockercli.RequireContainerRef(req.Container); err != nil {
			return none, err
		}
		target, err := s.deps.Reads.RequireRunningContainer(ctx, req.Container)
		if err != nil {
			return none, err
		}
		launch = terminal.Launch{
			Kind:          terminal.KindExec,
			ContainerID:   target.ID,
			ContainerName: target.Name,
			Shell:         sh,
			Identity:      target.Identity,
		}
		if err := refuseProtected(requestOf(ctx), launch.Protection()); err != nil {
			return none, err
		}
	default:
		if kind == "" {
			return none, syserr.BadRequest("kind is required: GLANCES or EXEC")
		}
		return none, syserr.BadRequest("kind must be GLANCES or EXEC, got: " + req.Kind)
	}

	created, err := s.deps.Terminals.Create(launch, callerSubject(requestOf(ctx)))
	if err != nil {
		return none, err
	}
	if created.Fresh {
		return apigen.OpenTerminal201(created.Session.View()), nil
	}
	return apigen.OpenTerminal200(created.Session.View()), nil
}

func (s *Server) handleCloseTerminal(ctx context.Context, call apigen.CloseTerminalCall) (none apigen.CloseTerminalAnswer, _ error) {
	id, err := uuid.Parse(call.ID())
	if err != nil || !s.deps.Terminals.Terminate(id) {
		return none, syserr.NotFound("no such terminal: " + call.ID())
	}
	return apigen.CloseTerminal204(), nil
}
