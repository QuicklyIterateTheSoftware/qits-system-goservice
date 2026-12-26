package testkit

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/ingress"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/reads"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/terminal"
)

// Idp is a fake qits-idp signing RS256 tokens, introspecting opaque qits_tok_
// bearers, and serving the target commissioning endpoints (/api/tokens, /api/clients).
type Idp struct {
	URL string
	key *rsa.PrivateKey
	srv *httptest.Server

	mu            sync.Mutex
	tokenSeq      int
	clientSeq     int
	liveTokens    map[string]map[string]any
	liveClients   map[string]map[string]any
	opaqueBearers map[string]grantedBearer
	Requests      []string
}

type grantedBearer struct {
	Subject string
	Roles   []string
	Claims  map[string]any
}

// NewIdp starts a fake qits-idp for the duration of t.
func NewIdp(t testing.TB) *Idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &Idp{
		key:           key,
		liveTokens:    map[string]map[string]any{},
		liveClients:   map[string]map[string]any{},
		opaqueBearers: map[string]grantedBearer{},
	}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	idp.srv = srv
	idp.URL = srv.URL + "/idp"

	mux.HandleFunc("GET /idp/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":         idp.URL,
			"jwks_uri":       idp.URL + "/jwks",
			"token_endpoint": idp.URL + "/token",
		})
	})
	mux.HandleFunc("GET /idp/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA",
				"kid": "k1",
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("POST /idp/api/tokens/introspect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		granted, ok := idp.opaqueBearers[body.Token]
		idp.mu.Unlock()
		if !ok {
			http.Error(w, `{"error":"not_found"}`, http.StatusNotFound)
			return
		}
		jwtStr, err := idp.signClaims(granted.Subject, granted.Claims, granted.Roles...)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"accessToken": jwtStr,
			"expiresIn":   3600,
		})
	})

	// Commissioning endpoints matching Java IdpStub exactly.
	mux.HandleFunc("/idp/api/tokens", idp.handleTokens)
	mux.HandleFunc("/idp/api/tokens/", idp.handleTokenByID)
	mux.HandleFunc("/idp/api/clients", idp.handleClients)
	mux.HandleFunc("/idp/api/clients/", idp.handleClientByID)

	return idp
}

func (i *Idp) handleTokens(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Requests = append(i.Requests, r.Method+" "+r.URL.Path)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"no client"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		i.tokenSeq++
		id := fmt.Sprintf("tok-%d", i.tokenSeq)
		tok := map[string]any{
			"tokenId":     id,
			"subject":     fmt.Sprintf("tok-subject-%d", i.tokenSeq),
			"contextKind": body["contextKind"],
			"contextId":   body["contextId"],
			"createdAt":   "2026-01-01T00:00:00Z",
		}
		i.liveTokens[id] = tok
		ans := make(map[string]any, len(tok)+1)
		for k, v := range tok {
			ans[k] = v
		}
		ans["token"] = fmt.Sprintf("qits_tok_suite-%d", i.tokenSeq)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(ans)
	case http.MethodGet:
		vals := make([]map[string]any, 0, len(i.liveTokens))
		for _, v := range i.liveTokens {
			vals = append(vals, v)
		}
		_ = json.NewEncoder(w).Encode(vals)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (i *Idp) handleTokenByID(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Requests = append(i.Requests, r.Method+" "+r.URL.Path)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"no client"}`))
		return
	}
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/idp/api/tokens/")
	if _, ok := i.liveTokens[id]; ok {
		delete(i.liveTokens, id)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (i *Idp) handleClients(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Requests = append(i.Requests, r.Method+" "+r.URL.Path)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"no client"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		i.clientSeq++
		id := fmt.Sprintf("target-runner-client-%d", i.clientSeq)
		cl := map[string]any{
			"clientId":    id,
			"contextKind": body["contextKind"],
			"contextId":   body["contextId"],
		}
		i.liveClients[id] = cl
		ans := make(map[string]any, len(cl)+1)
		for k, v := range cl {
			ans[k] = v
		}
		ans["secret"] = fmt.Sprintf("target-runner-s3cr3t-%d", i.clientSeq)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(ans)
	case http.MethodGet:
		vals := make([]map[string]any, 0, len(i.liveClients))
		for _, v := range i.liveClients {
			vals = append(vals, v)
		}
		_ = json.NewEncoder(w).Encode(vals)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (i *Idp) handleClientByID(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Requests = append(i.Requests, r.Method+" "+r.URL.Path)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"no client"}`))
		return
	}
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/idp/api/clients/")
	if _, ok := i.liveClients[id]; ok {
		delete(i.liveClients, id)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// Reset clears commissioning counters, live tokens/clients, and opaque bearers.
func (i *Idp) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenSeq = 0
	i.clientSeq = 0
	i.liveTokens = map[string]map[string]any{}
	i.liveClients = map[string]map[string]any{}
	i.opaqueBearers = map[string]grantedBearer{}
	i.Requests = nil
}

// GrantBearer registers an opaque bearer (either "Bearer qits_tok_..." or "qits_tok_...")
// so auth.Normalizer exchanges it for a signed JWT with subject & roles.
func (i *Idp) GrantBearer(bearer, subject string, roles ...string) {
	tok := strings.TrimPrefix(bearer, "Bearer ")
	i.mu.Lock()
	defer i.mu.Unlock()
	i.opaqueBearers[tok] = grantedBearer{Subject: subject, Roles: append([]string(nil), roles...)}
}

// GrantPerson is GrantBearer for a person who signed in: credential_type cli.
func (i *Idp) GrantPerson(bearer, subject string, roles ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.opaqueBearers[strings.TrimPrefix(bearer, "Bearer ")] = grantedBearer{
		Subject: subject, Roles: append([]string(nil), roles...), Claims: map[string]any{"credential_type": "cli"},
	}
}

// Validator returns an auth.Validator trusting this fake IDP.
func (i *Idp) Validator() *auth.Validator { return &auth.Validator{IdpURL: i.URL} }

// Mint signs a JWT for subject "an-operator" holding roles.
func (i *Idp) Mint(t testing.TB, roles ...string) string {
	t.Helper()
	return i.MintSub(t, "an-operator", roles...)
}

// MintSub signs a JWT for the given subject holding roles.
func (i *Idp) MintSub(t testing.TB, sub string, roles ...string) string {
	t.Helper()
	s, err := i.signJWT(sub, roles...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// MintPerson signs a JWT as qits-idp does for a person who signed in: credential_type cli.
func (i *Idp) MintPerson(t testing.TB, sub string, roles ...string) string {
	t.Helper()
	return i.MintWith(t, sub, map[string]any{"credential_type": "cli"}, roles...)
}

// MintWith signs a JWT for sub holding roles, with more claims.
func (i *Idp) MintWith(t testing.TB, sub string, more map[string]any, roles ...string) string {
	t.Helper()
	s, err := i.signClaims(sub, more, roles...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (i *Idp) signJWT(sub string, roles ...string) (string, error) {
	return i.signClaims(sub, nil, roles...)
}

func (i *Idp) signClaims(sub string, more map[string]any, roles ...string) (string, error) {
	c := jwt.MapClaims{
		"iss":    i.URL,
		"aud":    auth.Audience,
		"sub":    sub,
		"exp":    time.Now().Add(time.Hour).Unix(),
		"iat":    time.Now().Unix(),
		"groups": roles,
	}
	for k, v := range more {
		c[k] = v
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	tok.Header["kid"] = "k1"
	return tok.SignedString(i.key)
}

// FakeDocker manages an isolated copy of the fake-docker script and its marker files.
type FakeDocker struct {
	Dir        string
	BinaryPath string
}

var fakeDockerMarkers = []string{
	"no-services",
	"no-nodes",
	"no-configs",
	"no-secrets",
	"no-node-tasks",
	"no-containers",
	"no-networks",
	"no-volumes",
	"no-images",
}

// NewFakeDocker copies testdata/fake-docker/docker into a temp dir for t.
func NewFakeDocker(t testing.TB) *FakeDocker {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve testkit file path")
	}
	src := filepath.Join(filepath.Dir(thisFile), "testdata", "fake-docker", "docker")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read fake-docker fixture %s: %v", src, err)
	}
	// Not t.TempDir: the fake appends to results.log from an EXIT trap after it logged the call, so
	// a child still finishing when the test ends would fail t.TempDir's cleanup with "directory not
	// empty". Removal retries until the child is done.
	dir, err := os.MkdirTemp("", "fake-docker-")
	if err != nil {
		t.Fatalf("make fake-docker dir: %v", err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for os.RemoveAll(dir) != nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	})
	dst := filepath.Join(dir, "docker")
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		t.Fatalf("write fake-docker %s: %v", dst, err)
	}
	return &FakeDocker{Dir: dir, BinaryPath: dst}
}

// SetMarker creates or deletes a marker file beside the fake-docker script.
func (f *FakeDocker) SetMarker(name string, present bool) error {
	p := filepath.Join(f.Dir, name)
	if present {
		return os.WriteFile(p, nil, 0o644)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ResetMarkers removes all empty-state markers and calls.log.
func (f *FakeDocker) ResetMarkers() {
	for _, m := range fakeDockerMarkers {
		_ = os.Remove(filepath.Join(f.Dir, m))
	}
	_ = os.Remove(filepath.Join(f.Dir, "calls.log"))
}

// Env is a fully wired qits-system-goservice instance for contract & integration tests.
type Env struct {
	Pool       *db.Pool
	Q          *store.Queries
	Cfg        config.Config
	Idp        *Idp
	Onboarding *Onboarding
	Projects   *Projects
	Artifacts  *Artifacts
	FakeDocker *FakeDocker
	Docker     *dockercli.CLI
	Reads      *reads.Reader
	Terminals  *terminal.Sessions
	Registry   *runner.Registry
	Health     *runner.HealthManager
	DockerRPC  *runner.DockerManager
	ExecRPC    *runner.ExecManager
	SignIns    *runner.SignInManager
	Targets    *targets.Service
	Server     *httptest.Server
	URL        string
}

// Start boots a migrated DB, fake IDP, fake Docker, runner managers, target service,
// and the full HTTP + WebSocket server wrapped with auth.Normalizer. mods change its configuration.
func Start(t *testing.T, mods ...func(*config.Config)) *Env {
	t.Helper()
	pool := OpenDB(t)
	idp := NewIdp(t)
	onb := NewOnboarding(t)
	projects := NewProjects(t)
	fd := NewFakeDocker(t)
	log := slog.Default()

	cfg := config.FromEnv()
	cfg.AppName = "qits-system"
	cfg.Environment = "dev"
	cfg.Domain = "wohlben.eu"
	cfg.AuthRequired = true
	cfg.DockerBinary = fd.BinaryPath
	cfg.DockerTimeout = 10 * time.Second
	cfg.GlancesImageRepo = "registry.qits.wohlben.eu/qits/glances"
	cfg.TerminalLingerTimeout = 2 * time.Second
	cfg.TerminalOriginDomain = "qits.wohlben.eu"
	cfg.IdpURL = idp.URL
	cfg.IdpClientID = "dev-qits-system"
	cfg.IdpClientSecret = "suite-secret"

	cfg.Targets.RunnerRegistry = "registry.qits.wohlben.eu"
	// Named here rather than taken from the pinned line, so the golden masters name the Go runner's
	// image whatever the line says (qits-4816); the Java runner's was archived (qits-4294).
	cfg.Targets.RunnerImage = runner.GoImageRepository
	// The node mirror's likewise, so moving the MIRROR_NODE line to the Go mirror moves no test (qits-5049).
	cfg.Targets.MirrorNodeImage = runner.JavaMirrorRepository
	cfg.Targets.SlotImages = []string{
		"registry.qits.wohlben.eu/qits/workspace",
		"registry.qits.wohlben.eu/qits/project-agent",
		"registry.qits.wohlben.eu/qits/build-images",
	}
	cfg.Targets.ProbeImageFallback = "registry.qits.wohlben.eu/qits/workspace:2026.1"
	cfg.Targets.DockerTimeout = 3 * time.Second
	cfg.Targets.ExecTimeout = 3 * time.Second
	cfg.Targets.SignInTimeout = 5 * time.Second
	cfg.Targets.HealthTimeout = 5 * time.Second
	cfg.Targets.LoginIssuesEnabled = false
	cfg.Targets.NodeMemoryReserve = "2g"
	cfg.Targets.OnboardingURL = onb.URL + "/onboarding"
	cfg.Targets.OnboardingPublicBase = "https://public.qits.wohlben.eu/onboarding"
	cfg.Targets.WorkspacesURL = "" // No test calls the platform's own.
	for _, mod := range mods {
		mod(&cfg)
	}

	cli := dockercli.New(cfg.DockerBinary, cfg.DockerTimeout, log)
	reader := reads.New(cli, 5000, 1048576)
	termSessions := terminal.NewSessions(cfg, cli, log)
	termSock := terminal.NewSocketHandler(termSessions, cfg.TerminalOriginDomain, 5*time.Second, log)

	q := store.New(pool.Pool)
	droppedStore := targets.NewDBDroppedStore(q)
	reg := runner.NewRegistry(
		cfg.Targets.ReconnectGrace,
		cfg.Targets.HeartbeatStaleAfter,
		cfg.Targets.DrainGrace,
		droppedStore,
		log,
	)
	healthMgr := runner.NewHealthManager(reg, cfg.Targets.HealthTimeout)
	dockerMgr := runner.NewDockerManager(reg, cfg.Targets.DockerTimeout)
	execMgr := runner.NewExecManager(reg, cfg.Targets.ExecTimeout)
	signInMgr := runner.NewSignInManager(reg, cfg.Targets.SignInTimeout)
	addresses := runner.NewAddresses(cfg)
	pins := runner.NewPins(cfg)
	installScript := runner.NewInstallScript(addresses, pins)

	comm := peers.NewCommissioner(cfg.IdpURL, cfg.IdpClientID, cfg.IdpClientSecret, &http.Client{Timeout: 5 * time.Second}, log)
	projectsClient := peers.NewProjectsClient(projects.URL,
		func(context.Context) (string, error) { return "Bearer suite-system-client", nil },
		&http.Client{Timeout: 5 * time.Second}, log)
	eventsPub := targets.NewEvents(nil, projectsClient, log)
	loginIssues := targets.NewLoginIssues(q, cfg.Targets, nil, nil, log)

	targetSvc := targets.NewService(
		pool.Pool, cfg, reg, healthMgr, dockerMgr, execMgr, signInMgr,
		addresses, pins, installScript, comm, projectsClient, eventsPub, loginIssues, log,
	)
	targetSvc.SetOnboarding(peers.NewOnboardingClient(cfg.Targets.OnboardingURL,
		func(context.Context) (string, error) { return "Bearer suite-system-client", nil },
		&http.Client{Timeout: 5 * time.Second}, log))
	arts := NewArtifacts()
	targetSvc.SetImageTags(arts)
	runnerSock := runner.NewSocketHandler(reg, healthMgr, dockerMgr, execMgr, signInMgr, targetSvc, log)

	baseHandler := server.New(server.Deps{
		Config:         cfg,
		Auth:           idp.Validator(),
		Reads:          reader,
		Terminals:      termSessions,
		TerminalSocket: termSock,
		Targets:        targetSvc,
		RunnerSocket:   runnerSock,
		Probes:         &health.Registry{},
		Workspaces:     peers.NewWorkspacesClient(cfg.Targets.WorkspacesURL, &http.Client{Timeout: 5 * time.Second}, log),
		Log:            log,
	})

	norm := &auth.Normalizer{
		Validator:   idp.Validator(),
		Client:      &auth.ClientCredentials{ClientID: cfg.IdpClientID, ClientSecret: cfg.IdpClientSecret},
		IdpURL:      idp.URL,
		Domain:      cfg.Domain,
		HealthPaths: ingress.HealthPaths,
		TokenTTL:    time.Millisecond,
		Log:         log,
	}

	srv := httptest.NewServer(norm.Middleware(baseHandler))
	t.Cleanup(func() {
		termSessions.CloseAll()
		targetSvc.Close()
		srv.Close()
	})

	return &Env{
		Pool:       pool,
		Q:          q,
		Cfg:        cfg,
		Idp:        idp,
		Onboarding: onb,
		Projects:   projects,
		Artifacts:  arts,
		FakeDocker: fd,
		Docker:     cli,
		Reads:      reader,
		Terminals:  termSessions,
		Registry:   reg,
		Health:     healthMgr,
		DockerRPC:  dockerMgr,
		ExecRPC:    execMgr,
		SignIns:    signInMgr,
		Targets:    targetSvc,
		Server:     srv,
		URL:        srv.URL,
	}
}

// Reset cleans all tables, terminals, runner state, fake-docker markers, and fake IdP.
func (e *Env) Reset(t testing.TB) {
	t.Helper()
	e.FakeDocker.ResetMarkers()
	e.Idp.Reset()
	e.Onboarding.Reset()
	e.Artifacts.Reset()
	e.Terminals.CloseAll()
	e.Targets.ResetInMemory()
	_, err := e.Pool.Exec(context.Background(), `
		TRUNCATE TABLE
			lease_exec,
			lease,
			work_volume,
			lost_work_volume,
			release_preparer,
			release_request_peak,
			target_audit,
			warm_image,
			login_issue,
			login_issue_sighting,
			target_maintenance_schedule,
			target
		CASCADE
	`)
	if err != nil {
		t.Fatalf("reset tables: %v", err)
	}
}

// FakeRunner is a real WebSocket client connected to /system/targets/socket.
type FakeRunner struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	inbox    chan protocol.Envelope
	mu       sync.Mutex
	onDocker func(map[string]any) map[string]any
	onExec   func(map[string]any) map[string]any
	done     chan struct{}
}

// DialRunner dials /system/targets/socket using authorization (e.g. "Bearer ...").
func (e *Env) DialRunner(t testing.TB, authorization string) *FakeRunner {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(e.URL, "http") + protocol.SocketPath
	ctx, cancel := context.WithCancel(context.Background())
	hdr := http.Header{}
	if authorization != "" {
		hdr.Set("Authorization", authorization)
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		cancel()
		t.Fatalf("dial runner socket: %v", err)
	}
	conn.SetReadLimit(16 << 20)
	fr := &FakeRunner{
		conn:   conn,
		ctx:    ctx,
		cancel: cancel,
		inbox:  make(chan protocol.Envelope, 64),
		done:   make(chan struct{}),
	}
	go fr.readLoop()
	t.Cleanup(func() { fr.Close() })
	return fr
}

func (f *FakeRunner) readLoop() {
	defer close(f.done)
	for {
		_, data, err := f.conn.Read(f.ctx)
		if err != nil {
			return
		}
		env, err := protocol.DecodeEnvelope(data)
		if err != nil {
			continue
		}
		f.mu.Lock()
		onDocker := f.onDocker
		onExec := f.onExec
		f.mu.Unlock()
		switch env.Type {
		case protocol.TypeDocker:
			if onDocker != nil {
				res := onDocker(env.Raw)
				_ = f.Send(res)
				continue
			}
		case protocol.TypeExec:
			if onExec != nil {
				res := onExec(env.Raw)
				_ = f.Send(res)
				continue
			}
		}
		select {
		case f.inbox <- env:
		default:
		}
	}
}

// OnDocker installs an auto-responder for incoming docker frames.
func (f *FakeRunner) OnDocker(fn func(map[string]any) map[string]any) {
	f.mu.Lock()
	f.onDocker = fn
	f.mu.Unlock()
}

// OnExec installs an auto-responder for incoming exec frames.
func (f *FakeRunner) OnExec(fn func(map[string]any) map[string]any) {
	f.mu.Lock()
	f.onExec = fn
	f.mu.Unlock()
}

// Send encodes and writes a protocol frame map to the server.
func (f *FakeRunner) Send(frame map[string]any) error {
	raw, err := protocol.Encode(frame)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	return f.conn.Write(ctx, websocket.MessageText, raw)
}

// Hello sends a runner hello matching Java FakeTargetRunner.
func (f *FakeRunner) Hello(slots int, credentialVolume string) error {
	return f.HelloVersion(config.PinnedSystemRunnerVersion, slots, credentialVolume, true)
}

// HelloVersion sends a runner hello with custom version and releaseIsolation flag.
func (f *FakeRunner) HelloVersion(version string, slots int, credentialVolume string, releaseIsolation bool) error {
	caps := map[string]any{
		"docker":           true,
		"arch":             "amd64",
		"os":               "linux",
		"slots":            slots,
		"engineId":         "ENGINE-1",
		"hostname":         "node-1",
		"credentialVolume": credentialVolume,
		"buildkit":         true,
		"releaseIsolation": releaseIsolation,
	}
	return f.Send(map[string]any{
		"type":              protocol.TypeHello,
		"runnerVersion":     version,
		"capabilityVersion": protocol.CapabilityVersion,
		"slots":             slots,
		"capabilities":      caps,
		"heldLeases":        []string{},
		"details":           map[string]any{},
	})
}

// AwaitFrame waits up to timeout for a frame matching pred.
func (f *FakeRunner) AwaitFrame(t testing.TB, timeout time.Duration, pred func(protocol.Envelope) bool) protocol.Envelope {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case env := <-f.inbox:
			if pred(env) {
				return env
			}
		case <-f.done:
			t.Fatalf("runner socket closed while waiting for frame")
		case <-deadline:
			t.Fatalf("timed out waiting for runner frame")
		}
	}
}

// Close shuts down the fake runner WebSocket.
func (f *FakeRunner) Close() {
	f.cancel()
	_ = f.conn.Close(websocket.StatusNormalClosure, "bye")
	<-f.done
}
