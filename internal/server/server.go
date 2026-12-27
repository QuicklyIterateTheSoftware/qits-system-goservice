// Package server wires every HTTP REST route, WebSocket endpoint, OpenAPI
// document, and health endpoint of qits-system-goservice.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"qits.wohlben.eu/qits-integrations-golib/apicall"
	"qits.wohlben.eu/qits-integrations-golib/apidocs"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-system-goservice/docs"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

const (
	roleAdmin        = "qits:admin"
	roleAdminAgent   = "qits:admin-agent"
	roleDeskAdmin    = "qits:desk-admin"
	roleSystem       = "qits:system"
	roleAgent        = "qits:agent"
	roleDesk         = "qits:desk"
	roleTargetReg    = "qits:target-runner-registration"
	roleTargetRunner = "qits:target-runner"
)

var (
	rolesOperator       = []string{roleAdmin, roleAdminAgent, roleDeskAdmin}
	rolesOperatorSystem = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
	rolesReadAll        = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem, roleAgent}
	rolesLeaseOwnerOrOp = []string{roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
	rolesTargetRegister = []string{roleTargetReg, roleAdmin, roleAdminAgent, roleDeskAdmin, roleSystem}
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

	apigen.RegisterLeaseController(m, s, s.gate, failed, wire)
	apigen.RegisterLeaseExecController(m, s, s.gate, failed, wire)
	apigen.RegisterLeaseImageBuildController(m, s, s.gate, failed, wire)
	apigen.RegisterLeaseLogPageController(m, s, s.gate, failed, wire)
	apigen.RegisterLeaseLogsController(m, s, s.gate, failed, wire)
	apigen.RegisterNodeController(m, s, s.gate, failed, wire)
	apigen.RegisterOverviewController(m, s, s.gate, failed, wire)
	apigen.RegisterTargetController(m, s, s.gate, failed, wire)
	apigen.RegisterReleasePreparerController(m, s, s.gate, failed, wire)
	apigen.RegisterSwarmController(m, s, s.gate, failed, wire)
	apigen.RegisterTargetDockerController(m, s, s.gate, failed, wire)
	apigen.RegisterTargetMaintenanceController(m, s, s.gate, failed, wire)
	apigen.RegisterTerminalController(m, s, s.gate, failed, wire)
	apigen.RegisterWorkVolumeController(m, s, s.gate, failed, wire)

	// --- Runner WebSocket control plane ---
	if s.deps.RunnerSocket != nil {
		m.Handle("/system/targets/socket", s.authenticate(s.deps.RunnerSocket))
	}
}

// wire is how the service reads calls: a parameter loses the spaces around it, and an empty one is
// not given.
var wire = apicall.Options{LooseParameters: true}

// rule is who may call an operation, and whether its {id} is a target.
type rule struct {
	roles []string
	// target is the name or the id of a target: withTarget puts the id in its place. The docker
	// operations resolve it themselves, since they need the target too.
	target bool
}

var rules = map[apicall.Operation]rule{
	apigen.OpListLeases:                      {rolesReadAll, false},
	apigen.OpCreateLease:                     {rolesLeaseOwnerOrOp, false},
	apigen.OpEndLease:                        {rolesLeaseOwnerOrOp, false},
	apigen.OpGetLease:                        {rolesReadAll, false},
	apigen.OpListLeaseExecs:                  {rolesReadAll, false},
	apigen.OpStartLeaseExec:                  {rolesLeaseOwnerOrOp, false},
	apigen.OpGetLeaseExec:                    {rolesReadAll, false},
	apigen.OpCancelLeaseExec:                 {rolesLeaseOwnerOrOp, false},
	apigen.OpLeaseExecLogPage:                {rolesLeaseOwnerOrOp, false},
	apigen.OpBeginLeaseImageBuild:            {rolesLeaseOwnerOrOp, false},
	apigen.OpEndLeaseImageBuild:              {rolesLeaseOwnerOrOp, false},
	apigen.OpLeaseLogPage:                    {rolesLeaseOwnerOrOp, false},
	apigen.OpLeaseLogs:                       {rolesOperator, false},
	apigen.OpResizeLeaseMemory:               {rolesLeaseOwnerOrOp, false},
	apigen.OpSetLeasePriority:                {rolesLeaseOwnerOrOp, false},
	apigen.OpRefreshLease:                    {rolesLeaseOwnerOrOp, false},
	apigen.OpReplaceLeaseSpec:                {rolesLeaseOwnerOrOp, false},
	apigen.OpListNodeContainers:              {rolesReadAll, false},
	apigen.OpGetNodeContainer:                {rolesReadAll, false},
	apigen.OpGetContainerLogs:                {rolesReadAll, false},
	apigen.OpListNodeImages:                  {rolesReadAll, false},
	apigen.OpListNodeNetworks:                {rolesReadAll, false},
	apigen.OpListNodeVolumes:                 {rolesReadAll, false},
	apigen.OpGetOverview:                     {rolesReadAll, false},
	apigen.OpListRunnerImagePins:             {rolesReadAll, false},
	apigen.OpListImagesInUse:                 {rolesReadAll, false},
	apigen.OpDeleteReleasePreparer:           {rolesLeaseOwnerOrOp, false},
	apigen.OpGetReleasePreparer:              {rolesReadAll, false},
	apigen.OpPutReleasePreparer:              {rolesLeaseOwnerOrOp, false},
	apigen.OpListSwarmConfigs:                {rolesReadAll, false},
	apigen.OpGetSwarmConfig:                  {rolesReadAll, false},
	apigen.OpListSwarmNodes:                  {rolesReadAll, false},
	apigen.OpGetSwarmNode:                    {rolesReadAll, false},
	apigen.OpListSwarmNodeTasks:              {rolesReadAll, false},
	apigen.OpListSwarmSecrets:                {rolesReadAll, false},
	apigen.OpListSwarmServices:               {rolesReadAll, false},
	apigen.OpGetSwarmService:                 {rolesReadAll, false},
	apigen.OpListTargets:                     {rolesReadAll, false},
	apigen.OpCreateTarget:                    {rolesOperatorSystem, false},
	apigen.OpGetTargetCapacity:               {rolesReadAll, false},
	apigen.OpGetTargetInstallScript:          {rolesTargetRegister, false},
	apigen.OpGetTargetsUsage:                 {rolesReadAll, false},
	apigen.OpListWarmImages:                  {rolesReadAll, false},
	apigen.OpDeleteTarget:                    {rolesOperator, true},
	apigen.OpGetTarget:                       {rolesReadAll, true},
	apigen.OpPatchTarget:                     {rolesOperatorSystem, true},
	apigen.OpTargetAudit:                     {rolesOperator, false},
	apigen.OpListTargetContainers:            {rolesOperator, false},
	apigen.OpRemoveTargetContainer:           {rolesOperator, false},
	apigen.OpInspectTargetContainer:          {rolesOperator, false},
	apigen.OpExecInTargetContainer:           {rolesOperator, false},
	apigen.OpTargetContainerLogs:             {rolesOperator, false},
	apigen.OpStopTargetContainer:             {rolesOperator, false},
	apigen.OpTargetDiskUsage:                 {rolesOperatorSystem, false},
	apigen.OpGcTargetBuildCache:              {rolesOperatorSystem, false},
	apigen.OpGcTargetImages:                  {rolesOperatorSystem, false},
	apigen.OpGcTargetVolumes:                 {rolesOperatorSystem, false},
	apigen.OpTargetVolumeSizes:               {rolesOperator, false},
	apigen.OpListTargetVolumes:               {rolesOperator, false},
	apigen.OpInspectTargetVolume:             {rolesOperator, false},
	apigen.OpGreenlightTarget:                {rolesOperatorSystem, true},
	apigen.OpGetTargetHealth:                 {rolesReadAll, true},
	apigen.OpRequestTargetHealthCheck:        {rolesOperatorSystem, true},
	apigen.OpRequestTargetLoginCheck:         {rolesOperatorSystem, true},
	apigen.OpClearTargetMaintenance:          {rolesMaintenance, true},
	apigen.OpSetTargetMaintenance:            {rolesMaintenance, true},
	apigen.OpListTargetMaintenanceSchedules:  {rolesReadAll, true},
	apigen.OpAddTargetMaintenanceSchedule:    {rolesMaintenance, true},
	apigen.OpRemoveTargetMaintenanceSchedule: {rolesMaintenance, true},
	apigen.OpResetTargetNodeMirror:           {rolesOperator, true},
	apigen.OpRegisterTarget:                  {rolesTargetRegister, true},
	apigen.OpCheckTargetRegistration:         {rolesOperatorSystem, true},
	apigen.OpRotateTargetRegistrationToken:   {rolesOperatorSystem, true},
	apigen.OpClearTargetRunnerImage:          {rolesOperator, true},
	apigen.OpSetTargetRunnerImage:            {rolesOperator, true},
	apigen.OpClearTargetMirrorImage:          {rolesOperator, true},
	apigen.OpSetTargetMirrorImage:            {rolesOperator, true},
	apigen.OpStartTargetSignIn:               {rolesOperator, true},
	apigen.OpCancelTargetSignIn:              {rolesOperator, true},
	apigen.OpGetTargetSignIn:                 {rolesOperator, true},
	apigen.OpSubmitTargetSignInCode:          {rolesOperator, true},
	apigen.OpRecalculateTargetSlots:          {rolesOperator, true},
	apigen.OpListTerminals:                   {rolesReadAll, false},
	apigen.OpOpenTerminal:                    {rolesOperatorSystem, false},
	apigen.OpCloseTerminal:                   {rolesOperatorSystem, false},
	apigen.OpListWorkVolumes:                 {rolesReadAll, false},
	apigen.OpPurgeWorkVolumeAsOperator:       {rolesOperator, false},
	apigen.OpPurgeWorkVolume:                 {rolesLeaseOwnerOrOp, false},
	apigen.OpHoldWorkVolume:                  {rolesLeaseOwnerOrOp, false},
}

// gate is the check of an operation's rule. The terminal's operation has none: it is a web socket
// too, which other roles may open, and asks itself.
func (s *Server) gate(op apicall.Operation, next http.Handler) http.Handler {
	if op == apigen.OpGetTerminal {
		return next
	}
	rule, ok := rules[op]
	if !ok {
		panic("the operation " + op.ID + " has no roles")
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		body := &watched{ReadCloser: r.Body}
		r.Body = body
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callKey{}, &httpCall{r, body})))
	}
	if rule.target {
		handler = s.withTarget(handler)
	}
	return s.withRoles(rule.roles, handler)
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

// isAdminPerson says whether the caller is a person with the admin role. The idp puts a context_kind
// into every token it commissions for an agent or a desk, also into one exchanged for it, and into no
// person's; roles alone do not tell the two apart. Without a token the ingress's roles are all there is,
// and there an agent's role beside the admin's makes the caller an agent.
func isAdminPerson(r *http.Request) bool {
	roles := callerRoles(r)
	if !slices.Contains(roles, roleAdmin) {
		return false
	}
	claims := auth.ClaimsFrom(r.Context())
	if claims == nil {
		return !slices.Contains(roles, roleAdminAgent) && !slices.Contains(roles, roleDeskAdmin)
	}
	return claims.ContextKind == "" && !strings.HasPrefix(claims.Subject, auth.DynamicClientPrefix) &&
		!strings.HasPrefix(claims.Subject, "tok-")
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

func isWebSocketRequest(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}
