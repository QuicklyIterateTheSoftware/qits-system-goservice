// Package server wires every HTTP REST route, WebSocket endpoint, OpenAPI
// document, and health endpoint of qits-system-goservice.
package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"qits.wohlben.eu/qits-integrations-golib/apidocs"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-system-goservice/docs"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

const (
	roleAdmin         = "qits:admin"
	roleAdminAgent    = "qits:admin-agent"
	roleDeskAdmin     = "qits:desk-admin"
	roleSystem        = "qits:system"
	roleAgent         = "qits:agent"
	roleDesk          = "qits:desk"
	roleTargetReg     = "qits:target-runner-registration"
	roleTargetRunner  = "qits:target-runner"
)

var (
	rolesOperator        = []string{roleAdmin, roleAdminAgent, roleDeskAdmin}
	rolesOperatorSystem  = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
	rolesReadAll         = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem, roleAgent}
	rolesLeaseOwnerOrOp  = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
	rolesTargetRegister  = []string{roleTargetReg, roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
	// rolesHolder are the roles a person may hold (qits-4754). A claim or a report also needs the
	// lease's holder as its subject, so no role alone opens one. qits:system is no person's.
	rolesHolder = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleDesk, roleAgent}
	// rolesMaintenance are who may change a target's maintenance windows (qits-3705): whoever may
	// change its settings in qits-system-service's PATCH /targets/{id}.
	rolesMaintenance = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleDesk, roleSystem}
)

// Deps holds all handlers' dependencies.
type Deps struct {
	Config         config.Config
	Auth           *auth.Validator
	Reads          *reads.Reader
	Terminals      *terminal.Sessions
	TerminalSocket *terminal.SocketHandler
	Targets        *targets.Service
	RunnerSocket   *runner.SocketHandler
	Probes         *health.Registry
	Log            *slog.Logger
}

// Server holds the constructed HTTP router for qits-system-goservice.
type Server struct {
	deps Deps
	mux  *http.ServeMux
}

// Mux is the subset of *http.ServeMux accepted by Register (compatible with contracts.Mux).
type Mux interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts all REST, WebSocket, OpenAPI, and health handlers onto mux.
func Register(mux Mux, deps Deps) *Server {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	s := &Server{deps: deps}
	s.registerRoutesOn(mux)
	return s
}

// New constructs a Server with all 77 REST operations, 2 WebSocket endpoints,
// OpenAPI / Swagger UI, and health endpoints registered.
func New(deps Deps) *Server {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	s := &Server{
		deps: deps,
		mux:  http.NewServeMux(),
	}
	s.registerRoutesOn(s.mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutesOn(m Mux) {

	// Health probes (/system/q/health/*) and OpenAPI (/system/q/openapi)
	qMux := http.NewServeMux()
	if s.deps.Probes != nil {
		s.deps.Probes.Register(qMux)
	} else {
		var empty health.Registry
		empty.Register(qMux)
	}
	qMux.Handle("GET /q/openapi", apidocs.Handler(docs.OpenAPI))
	m.Handle("/system/q/", http.StripPrefix("/system", qMux))

	// --- System / Host / Node / Swarm / Terminals ---
	m.HandleFunc("GET /system/api/overview", s.withRoles(rolesReadAll, s.handleOverview))
	m.HandleFunc("GET /system/api/nodes/{id}/containers", s.withRoles(rolesReadAll, s.handleNodeContainers))
	m.HandleFunc("GET /system/api/nodes/{id}/containers/{cid}", s.withRoles(rolesReadAll, s.handleNodeContainer))
	m.HandleFunc("GET /system/api/nodes/{id}/containers/{cid}/logs", s.withRoles(rolesReadAll, s.handleNodeContainerLogs))
	m.HandleFunc("GET /system/api/nodes/{id}/images", s.withRoles(rolesReadAll, s.handleNodeImages))
	m.HandleFunc("GET /system/api/nodes/{id}/volumes", s.withRoles(rolesReadAll, s.handleNodeVolumes))
	m.HandleFunc("GET /system/api/nodes/{id}/networks", s.withRoles(rolesReadAll, s.handleNodeNetworks))

	m.HandleFunc("GET /system/api/swarm/nodes", s.withRoles(rolesReadAll, s.handleSwarmNodes))
	m.HandleFunc("GET /system/api/swarm/nodes/{id}", s.withRoles(rolesReadAll, s.handleSwarmNode))
	m.HandleFunc("GET /system/api/swarm/nodes/{id}/tasks", s.withRoles(rolesReadAll, s.handleSwarmNodeTasks))
	m.HandleFunc("GET /system/api/swarm/services", s.withRoles(rolesReadAll, s.handleSwarmServices))
	m.HandleFunc("GET /system/api/swarm/services/{id}", s.withRoles(rolesReadAll, s.handleSwarmService))
	m.HandleFunc("GET /system/api/swarm/configs", s.withRoles(rolesReadAll, s.handleSwarmConfigs))
	m.HandleFunc("GET /system/api/swarm/configs/{id}", s.withRoles(rolesReadAll, s.handleSwarmConfig))
	m.HandleFunc("GET /system/api/swarm/secrets", s.withRoles(rolesReadAll, s.handleSwarmSecrets))

	m.HandleFunc("GET /system/api/terminals", s.withRoles(rolesReadAll, s.handleListTerminals))
	m.HandleFunc("POST /system/api/terminals", s.withRoles(rolesOperatorSystem, s.handleOpenTerminal))
	// GET /system/api/terminals/{id} handles BOTH REST metadata GET and WebSocket upgrade!
	m.HandleFunc("GET /system/api/terminals/{id}", s.handleTerminalGetOrWS)
	m.HandleFunc("DELETE /system/api/terminals/{id}", s.withRoles(rolesOperatorSystem, s.handleCloseTerminal))

	// --- Targets ---
	m.HandleFunc("GET /system/api/targets", s.withRoles(rolesReadAll, s.handleListTargets))
	// The runner image tags the registry gc must keep (qits-4786); qits-orchestrator reads it as qits:system.
	m.HandleFunc("GET /system/api/pins", s.withRoles(rolesReadAll, s.handleRunnerImagePins))
	// This, PATCH, registration-token and greenlight admit qits:system: the bootstrap sets up the first
	// target with it (qits-4832), and by the ruling of qits-543 it opens every service door.
	m.HandleFunc("POST /system/api/targets", s.withRoles(rolesOperatorSystem, s.handleCreateTarget))
	m.HandleFunc("GET /system/api/targets/install.sh", s.withRoles(rolesTargetRegister, s.handleInstallScript))
	m.HandleFunc("GET /system/api/targets/capacity", s.withRoles(rolesReadAll, s.handleTargetsCapacity))
	m.HandleFunc("GET /system/api/targets/usage", s.withRoles(rolesReadAll, s.handleTargetsUsage))
	m.HandleFunc("GET /system/api/targets/warm-images", s.withRoles(rolesReadAll, s.handleWarmImages))

	// {id} is the target's name or its id. withTarget puts the id in its place, after the role check.
	// The docker routes resolve it themselves, since they need the target too.
	m.HandleFunc("GET /system/api/targets/{id}", s.withRoles(rolesReadAll, s.withTarget(s.handleGetTarget)))
	m.HandleFunc("PATCH /system/api/targets/{id}", s.withRoles(rolesOperatorSystem, s.withTarget(s.handlePatchTarget)))
	m.HandleFunc("DELETE /system/api/targets/{id}", s.withRoles(rolesOperator, s.withTarget(s.handleDeleteTarget)))
	m.HandleFunc("POST /system/api/targets/{id}/registration-token", s.withRoles(rolesOperatorSystem, s.withTarget(s.handleRotateRegistrationToken)))
	m.HandleFunc("POST /system/api/targets/{id}/register", s.withRoles(rolesTargetRegister, s.withTarget(s.handleRegisterTarget)))
	m.HandleFunc("POST /system/api/targets/{id}/registration-check", s.withRoles(rolesOperatorSystem, s.withTarget(s.handleRegistrationCheck)))
	m.HandleFunc("POST /system/api/targets/{id}/greenlight", s.withRoles(rolesOperatorSystem, s.withTarget(s.handleGreenlightTarget)))
	m.HandleFunc("GET /system/api/targets/{id}/health", s.withRoles(rolesReadAll, s.withTarget(s.handleGetTargetHealth)))
	m.HandleFunc("POST /system/api/targets/{id}/healthcheck", s.withRoles(rolesOperatorSystem, s.withTarget(s.handleTriggerHealthCheck)))
	m.HandleFunc("POST /system/api/targets/{id}/login-check", s.withRoles(rolesOperatorSystem, s.withTarget(s.handleLoginCheck)))
	m.HandleFunc("POST /system/api/targets/{id}/node-mirror/reset", s.withRoles(rolesOperator, s.withTarget(s.handleResetNodeMirror)))
	m.HandleFunc("POST /system/api/targets/{id}/slots/recalculate", s.withRoles(rolesOperator, s.withTarget(s.handleRecalculateSlots)))
	// The target's own runner image, its per-target runner pin (qits-4294).
	m.HandleFunc("PUT /system/api/targets/{id}/runner-image", s.withRoles(rolesOperator, s.withTarget(s.handleSetTargetRunnerImage)))
	m.HandleFunc("DELETE /system/api/targets/{id}/runner-image", s.withRoles(rolesOperator, s.withTarget(s.handleClearTargetRunnerImage)))

	// Target maintenance windows (qits-3705)
	m.HandleFunc("POST /system/api/targets/{id}/maintenance", s.withRoles(rolesMaintenance, s.withTarget(s.handleSetTargetMaintenance)))
	m.HandleFunc("DELETE /system/api/targets/{id}/maintenance", s.withRoles(rolesMaintenance, s.withTarget(s.handleClearTargetMaintenance)))
	m.HandleFunc("GET /system/api/targets/{id}/maintenance/schedules", s.withRoles(rolesReadAll, s.withTarget(s.handleListTargetMaintenanceSchedules)))
	m.HandleFunc("POST /system/api/targets/{id}/maintenance/schedules", s.withRoles(rolesMaintenance, s.withTarget(s.handleAddTargetMaintenanceSchedule)))
	m.HandleFunc("DELETE /system/api/targets/{id}/maintenance/schedules/{scheduleId}", s.withRoles(rolesMaintenance, s.withTarget(s.handleRemoveTargetMaintenanceSchedule)))

	// Target Sign-Ins
	m.HandleFunc("POST /system/api/targets/{id}/sign-ins", s.withRoles(rolesOperator, s.withTarget(s.handleStartSignIn)))
	m.HandleFunc("GET /system/api/targets/{id}/sign-ins/{signInId}", s.withRoles(rolesOperator, s.withTarget(s.handleGetSignIn)))
	m.HandleFunc("POST /system/api/targets/{id}/sign-ins/{signInId}/code", s.withRoles(rolesOperator, s.withTarget(s.handleSignInCode)))
	m.HandleFunc("DELETE /system/api/targets/{id}/sign-ins/{signInId}", s.withRoles(rolesOperator, s.withTarget(s.handleCancelSignIn)))

	// Target Remote Docker Operations
	m.HandleFunc("GET /system/api/targets/{id}/docker/containers", s.withRoles(rolesOperator, s.handleTargetDockerContainers))
	m.HandleFunc("GET /system/api/targets/{id}/docker/containers/{name}", s.withRoles(rolesOperator, s.handleTargetDockerInspectContainer))
	m.HandleFunc("GET /system/api/targets/{id}/docker/containers/{name}/logs", s.withRoles(rolesOperator, s.handleTargetDockerContainerLogs))
	m.HandleFunc("POST /system/api/targets/{id}/docker/containers/{name}/exec", s.withRoles(rolesOperator, s.handleTargetDockerContainerExec))
	m.HandleFunc("POST /system/api/targets/{id}/docker/containers/{name}/stop", s.withRoles(rolesOperator, s.handleTargetDockerContainerStop))
	m.HandleFunc("DELETE /system/api/targets/{id}/docker/containers/{name}", s.withRoles(rolesOperator, s.handleTargetDockerContainerRemove))
	m.HandleFunc("GET /system/api/targets/{id}/docker/volumes", s.withRoles(rolesOperator, s.handleTargetDockerVolumes))
	m.HandleFunc("GET /system/api/targets/{id}/docker/volumes/{name}", s.withRoles(rolesOperator, s.handleTargetDockerInspectVolume))
	m.HandleFunc("GET /system/api/targets/{id}/docker/disk-usage", s.withRoles(rolesOperatorSystem, s.handleTargetDockerDiskUsage))
	m.HandleFunc("GET /system/api/targets/{id}/docker/volume-sizes", s.withRoles(rolesOperator, s.handleTargetDockerVolumeSizes))
	m.HandleFunc("GET /system/api/targets/{id}/docker/audit", s.withRoles(rolesOperator, s.handleTargetDockerAudit))
	// Host cleanup (qits-4262): the docker write doors' roles plus qits:system, qits-orchestrator's.
	m.HandleFunc("POST /system/api/targets/{id}/docker/gc/images", s.withRoles(rolesOperatorSystem, s.handleTargetDockerGCImages))
	m.HandleFunc("POST /system/api/targets/{id}/docker/gc/volumes", s.withRoles(rolesOperatorSystem, s.handleTargetDockerGCVolumes))
	m.HandleFunc("POST /system/api/targets/{id}/docker/gc/build-cache", s.withRoles(rolesOperatorSystem, s.handleTargetDockerGCBuildCache))

	// --- Leases & Lease Execs ---
	m.HandleFunc("GET /system/api/leases", s.withRoles(rolesReadAll, s.handleListLeases))
	m.HandleFunc("POST /system/api/leases", s.withRoles(rolesLeaseOwnerOrOp, s.handleCreateLease))
	m.HandleFunc("GET /system/api/leases/{id}", s.withRoles(rolesReadAll, s.handleGetLease))
	m.HandleFunc("DELETE /system/api/leases/{id}", s.withRoles(rolesLeaseOwnerOrOp, s.handleEndLease))
	m.HandleFunc("PUT /system/api/leases/{id}/spec", s.withRoles(rolesLeaseOwnerOrOp, s.handleReplaceLeaseSpec))
	m.HandleFunc("PUT /system/api/leases/{id}/memory", s.withRoles(rolesLeaseOwnerOrOp, s.handleResizeLease))
	m.HandleFunc("PUT /system/api/leases/{id}/priority", s.withRoles(rolesLeaseOwnerOrOp, s.handleReprioritizeLease))
	m.HandleFunc("POST /system/api/leases/{id}/refresh", s.withRoles(rolesLeaseOwnerOrOp, s.handleRefreshLease))
	m.HandleFunc("POST /system/api/leases/{id}/claim", s.withRoles(rolesHolder, s.handleClaimLease))
	m.HandleFunc("POST /system/api/leases/{id}/report", s.withRoles(rolesHolder, s.handleReportLease))
	m.HandleFunc("GET /system/api/leases/{id}/logs", s.withRoles(rolesOperator, s.handleLeaseLogs))
	m.HandleFunc("GET /system/api/leases/{id}/log-page", s.withRoles(rolesLeaseOwnerOrOp, s.handleLeaseLogPage))

	m.HandleFunc("GET /system/api/leases/{id}/execs", s.withRoles(rolesReadAll, s.handleListLeaseExecs))
	m.HandleFunc("POST /system/api/leases/{id}/execs", s.withRoles(rolesLeaseOwnerOrOp, s.handleStartLeaseExec))
	m.HandleFunc("GET /system/api/leases/{id}/execs/{execId}", s.withRoles(rolesReadAll, s.handleGetLeaseExec))
	m.HandleFunc("GET /system/api/leases/{id}/execs/{execId}/log-page", s.withRoles(rolesLeaseOwnerOrOp, s.handleLeaseExecLogPage))
	m.HandleFunc("POST /system/api/leases/{id}/execs/{execId}/cancel", s.withRoles(rolesLeaseOwnerOrOp, s.handleCancelLeaseExec))

	// --- Release Preparer ---
	m.HandleFunc("GET /system/api/release-preparer", s.withRoles(rolesReadAll, s.handleGetReleasePreparer))
	m.HandleFunc("PUT /system/api/release-preparer", s.withRoles(rolesLeaseOwnerOrOp, s.handlePutReleasePreparer))
	m.HandleFunc("DELETE /system/api/release-preparer", s.withRoles(rolesLeaseOwnerOrOp, s.handleDeleteReleasePreparer))

	// --- Work Volumes ---
	m.HandleFunc("GET /system/api/work-volumes", s.withRoles(rolesReadAll, s.handleListWorkVolumes))
	m.HandleFunc("PUT /system/api/work-volumes/{workKey}", s.withRoles(rolesLeaseOwnerOrOp, s.handleHoldWorkVolume))
	m.HandleFunc("DELETE /system/api/work-volumes/{workKey}", s.withRoles(rolesLeaseOwnerOrOp, s.handlePurgeOwnWorkVolume))
	m.HandleFunc("DELETE /system/api/work-volumes/{ownerApp}/{workKey}", s.withRoles(rolesOperator, s.handlePurgeOperatorWorkVolume))

	// --- Runner WebSocket control plane ---
	if s.deps.RunnerSocket != nil {
		m.Handle("/system/targets/socket", s.authenticate(s.deps.RunnerSocket))
	}
}

// --- Auth & caller helpers ---

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Auth != nil && auth.ClaimsFrom(r.Context()) == nil {
			if raw, ok := bearerToken(r); ok {
				claims, err := s.deps.Auth.Validate(r.Context(), raw)
				if err != nil {
					if errors.Is(err, auth.ErrUnauthenticated) {
						syserr.WriteJSON(w, http.StatusUnauthorized, syserr.ErrorBody{Message: "invalid bearer token"})
					} else {
						syserr.WriteJSON(w, http.StatusServiceUnavailable, syserr.ErrorBody{Message: "cannot check the bearer now"})
					}
					return
				}
				r = r.WithContext(auth.SettleChain(auth.WithClaims(r.Context(), claims), claims))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
		return "", false
	}
	return strings.TrimSpace(tok), true
}

func (s *Server) withRoles(allowed []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Auth != nil && auth.ClaimsFrom(r.Context()) == nil {
			if raw, ok := bearerToken(r); ok {
				claims, err := s.deps.Auth.Validate(r.Context(), raw)
				if err != nil {
					if errors.Is(err, auth.ErrUnauthenticated) {
						syserr.WriteJSON(w, http.StatusUnauthorized, syserr.ErrorBody{Message: "invalid bearer token"})
					} else {
						syserr.WriteJSON(w, http.StatusServiceUnavailable, syserr.ErrorBody{Message: "cannot check the bearer now"})
					}
					return
				}
				r = r.WithContext(auth.SettleChain(auth.WithClaims(r.Context(), claims), claims))
			}
		}
		if !s.hasAnyRole(r, allowed) {
			claims := auth.ClaimsFrom(r.Context())
			if claims == nil && r.Header.Get("X-Qits-User") == "" {
				syserr.WriteJSON(w, http.StatusUnauthorized, syserr.ErrorBody{Message: "authentication required"})
				return
			}
			syserr.WriteJSON(w, http.StatusForbidden, syserr.ErrorBody{Message: "insufficient roles"})
			return
		}
		next(w, r)
	}
}

func (s *Server) hasAnyRole(r *http.Request, allowed []string) bool {
	roles := callerRoles(r)
	if len(roles) == 0 && !s.deps.Config.AuthRequired {
		return true
	}
	for _, want := range allowed {
		for _, have := range roles {
			if have == want {
				return true
			}
		}
	}
	return false
}

func isOperator(r *http.Request) bool {
	for _, role := range callerRoles(r) {
		if role == roleAdmin || role == roleAdminAgent || role == roleDeskAdmin {
			return true
		}
	}
	return false
}

func callerRoles(r *http.Request) []string {
	if claims := auth.ClaimsFrom(r.Context()); claims != nil && len(claims.Groups) > 0 {
		return claims.Groups
	}
	if hdr := strings.TrimSpace(r.Header.Get("X-Qits-Roles")); hdr != "" {
		parts := strings.Split(hdr, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}

func callerSubject(r *http.Request) string {
	if claims := auth.ClaimsFrom(r.Context()); claims != nil && claims.Subject != "" {
		return claims.Subject
	}
	if u := strings.TrimSpace(r.Header.Get("X-Qits-User")); u != "" {
		return u
	}
	return "unknown"
}

func callerOperator(r *http.Request) targets.Operator {
	return targets.Operator{
		Actor: callerSubject(r),
		Roles: strings.Join(callerRoles(r), ","),
	}
}

func (s *Server) ownerApp(r *http.Request) string {
	return targets.ResolveOwnerApp(callerSubject(r), s.deps.Config.Environment)
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return syserr.BadRequest("could not read request body")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return syserr.BadRequest("invalid JSON body: " + err.Error())
	}
	return nil
}

func isWebSocketRequest(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}
