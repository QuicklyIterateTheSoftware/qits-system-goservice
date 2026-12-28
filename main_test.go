package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-system-golib/leases"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// emptyDatabase creates a fresh, unmigrated database on the embedded Postgres, runs the setup
// statements on it and answers its postgres:// URL: run() migrates it itself.
func emptyDatabase(t *testing.T, setup ...string) string {
	t.Helper()
	return pgtest.Database(t, func(ctx context.Context, dsn string) error {
		if len(setup) == 0 {
			return nil
		}
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return fmt.Errorf("connect for setup: %w", err)
		}
		defer c.Close(ctx)
		for _, stmt := range setup {
			if _, err := c.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("setup %q: %w", stmt, err)
			}
		}
		return nil
	})
}

// idpWithTokenEndpoint fronts the fake IdP with the client-credentials /token endpoint it lacks,
// so the service's own bearer (eventstream, telemetry, peers) can be minted.
func idpWithTokenEndpoint(t *testing.T, idp *testkit.Idp) string {
	t.Helper()
	target, _ := url.Parse(strings.TrimSuffix(idp.URL, "/idp"))
	proxy := httputil.NewSingleHostReverseProxy(target)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /idp/token", func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": idp.MintSub(t, user, "qits:system"),
			"expires_in":   3600,
		})
	})
	mux.Handle("/", proxy)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/idp"
}

// releaseFrame is the one event in the fake qits-events log: a workspace image release.
const releaseFrame = `{"id":"0193f2a4-0000-7000-8000-000000000001","name":"SoftwareRelease","occurredAt":"2026-12-21T08:00:00Z",` +
	`"payload":"{\"packageType\":\"docker\",\"packageName\":\"qits/workspace\",\"version\":\"2026.1221.1\",\"repoName\":\"qits-workspace-godaemon\"}"}`

// fakeEvents is a qits-events whose log holds one SoftwareRelease: the first page of a read
// naming SoftwareRelease answers it, every later page is the head of the log.
func fakeEvents(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if reads.Add(1) == 1 {
				// A first read that takes a moment: the ticker that moves queued releases sees
				// the bus still catching up, and leaves them queued.
				time.Sleep(150 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			q := r.URL.Query()
			if strings.Contains(q.Get("name"), "SoftwareRelease") && q.Get("cursor") == "" {
				_, _ = io.WriteString(w, `{"events":[`+releaseFrame+`],"nextCursor":null}`)
				return
			}
			_, _ = io.WriteString(w, `{"events":[],"nextCursor":null}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &reads
}

// sink answers 200 to everything and counts what reached it (telemetry, peers).
func sink(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

type service struct {
	idp     *testkit.Idp
	onb     *testkit.Onboarding
	docker  *testkit.FakeDocker
	base    string // the plain listener, set by launch
	secure  string // the TLS listener, set by launch when there is one
	events  *atomic.Int64
	metrics *atomic.Int64
}

// baseEnv sets the environment of a fully wired service: its own database and eventstream
// database, the fake IdP, fake docker, a fake qits-events, telemetry into a sink, and every
// background ticker short so each fires during the test. Nothing points at the platform.
func baseEnv(t *testing.T) *service {
	t.Helper()
	idp := testkit.NewIdp(t)
	onb := testkit.NewOnboarding(t)
	fd := testkit.NewFakeDocker(t)
	eventsURL, reads := fakeEvents(t)
	telURL, metrics := sink(t)
	peersURL, _ := sink(t)

	for k, v := range map[string]string{
		// A domain that resolves nowhere, and every address it would derive set explicitly, so
		// nothing reaches the platform the test container itself lives on.
		"QITS_DOMAIN":                              "example.invalid",
		"QITS_TOKEN":                               "",
		"QITS_TRUST_ANCHORS":                       "",
		"QITS_SERVED_HOSTS":                        "",
		"QITS_TLS_CERT_FILE":                       "",
		"QITS_TLS_KEY_FILE":                        "",
		"QITS_EVENTSTREAM_NAME_PREFIX":             "",
		"TMPDIR":                                   t.TempDir(),
		"QITS_HTTP_PORT":                           "0",
		"QITS_SHUTDOWN_DELAY":                      "-1s",
		"QITS_RESOURCE_DB_URL":                     emptyDatabase(t),
		"QITS_RESOURCE_DB_USERNAME":                "",
		"QITS_RESOURCE_DB_PASSWORD":                "",
		"QITS_EVENTSTREAM_ENABLED":                 "true",
		"QITS_RESOURCE_EVENTSTREAM_URL":            emptyDatabase(t),
		"QITS_EVENTS_URL":                          eventsURL,
		"QITS_RESOURCE_IDP_URL":                    idpWithTokenEndpoint(t, idp),
		"QITS_RESOURCE_IDP_CLIENT_ID":              "dev-qits-system",
		"QITS_RESOURCE_IDP_CLIENT_SECRET":          "suite-secret",
		"QITS_TELEMETRY_ENABLED":                   "true",
		"QITS_TELEMETRY_ENDPOINT":                  telURL,
		"QITS_SYSTEM_DOCKER_BINARY":                fd.BinaryPath,
		"QITS_SYSTEM_GLANCES_IMAGE_REPO":           "registry.example.test/hub/glances",
		"QITS_SYSTEM_HOST_CGROUP":                  t.TempDir(),
		"QITS_PROJECTS_URL":                        peersURL + "/projects",
		"QITS_EGRESS_URL":                          peersURL + "/egress",
		"QITS_ONBOARDING_URL":                      onb.URL + "/onboarding",
		"QITS_ONBOARDING_PUBLIC_BASE":              "https://public.example.test/onboarding",
		"QITS_SYSTEM_TARGETS_RUNNER_REGISTRY":      "registry.example.test",
		"QITS_SYSTEM_TARGETS_LOGIN_ISSUES_ENABLED": "false",

		"QITS_SYSTEM_CONTAINER_MEMORY_INTERVAL":          "20ms",
		"QITS_SYSTEM_TARGETS_HEARTBEAT_INTERVAL":         "20ms",
		"QITS_SYSTEM_TARGETS_ESTATE_INTERVAL":            "20ms",
		"QITS_SYSTEM_LEASES_ENDING_CHECK_INTERVAL":       "20ms",
		"QITS_SYSTEM_TARGETS_OFFLINE_INTERVAL":           "20ms",
		"QITS_SYSTEM_TARGETS_MAINTENANCE_CHECK_INTERVAL": "20ms",
		"QITS_SYSTEM_TARGETS_IMAGES_IN_USE_INTERVAL":     "20ms",
		"QITS_SYSTEM_LEASES_RETENTION_INTERVAL":          "20ms",
		"QITS_SYSTEM_TARGETS_HEALTH_INTERVAL":            "20ms",
		"QITS_SYSTEM_TARGETS_COMMISSION_INTERVAL":        "20ms",
		"QITS_SYSTEM_TARGETS_RELEASE_PREPARER_INTERVAL":  "20ms",
		"QITS_SYSTEM_TARGETS_LOGIN_ISSUES_INTERVAL":      "20ms",
		"OTEL_METRIC_EXPORT_INTERVAL":                    "50",
	} {
		t.Setenv(k, v)
	}
	return &service{idp: idp, onb: onb, docker: fd, events: reads, metrics: metrics}
}

var plainClient = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

func get(t *testing.T, c *http.Client, u, bearer string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// launch runs serve in the background until it listens. The channel gets what serve returns.
func launch[R any](t *testing.T, s *service, serve func(listening func(plain, secure net.Addr)) R) <-chan R {
	t.Helper()
	done := make(chan R, 1)
	up := make(chan struct{})
	go func() {
		done <- serve(func(plain, secure net.Addr) {
			s.base = fmt.Sprintf("http://127.0.0.1:%d", plain.(*net.TCPAddr).Port)
			if secure != nil {
				s.secure = fmt.Sprintf("https://127.0.0.1:%d", secure.(*net.TCPAddr).Port)
			}
			close(up)
		})
	}()
	select {
	case <-up:
	case r := <-done:
		t.Fatalf("the service returned %v before it listened", r)
	case <-time.After(30 * time.Second):
		t.Fatal("the service never listened")
	}
	return done
}

func launchRun(t *testing.T, ctx context.Context, s *service) <-chan error {
	t.Helper()
	return launch(t, s, func(listening func(plain, secure net.Addr)) error { return run(ctx, listening) })
}

// awaitReady polls the readiness probe until it answers 200 or the service ended.
func awaitReady[R any](t *testing.T, c *http.Client, base string, done <-chan R) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case r := <-done:
			t.Fatalf("the service returned %v before it was ready", r)
		default:
		}
		if res, err := c.Get(base + "/system/q/health/ready"); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the service never became ready")
}

func awaitReturn[R any](t *testing.T, done <-chan R) (r R) {
	t.Helper()
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the service did not return after it was stopped")
	}
	return r
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The service as it starts: it migrates its database, answers the readiness probe without a
// credential, refuses an anonymous, a stranger's and an under-privileged caller, serves an
// operator through the docker CLI, reads the event log, exports telemetry, and returns cleanly
// when its context ends. (TokenValidationBootstrapIT, PackagedSurfaceIT.)
func TestRunServesTheWiredServiceAndStopsWithItsContext(t *testing.T) {
	s := baseEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := launchRun(t, ctx, s)
	awaitReady(t, plainClient, s.base, done)

	admin := s.idp.Mint(t, "qits:admin")
	for _, c := range []struct {
		path, bearer string
		want         int
	}{
		{"/system/q/health/ready", "", 200},
		{"/system/q/health/live", "", 200},
		{"/system/q/openapi", "", 200},
		{"/system/api/overview", "", 401},
		{"/system/api/terminals", "", 401},
		{"/system/api/overview", "not-a-token", 401},
		{"/system/api/overview", s.idp.Mint(t, "qits:unrelated"), 403},
		{"/system/api/overview", admin, 200},
		{"/system/api/swarm/nodes", admin, 200},
		{"/system/api/targets", admin, 200},
		{"/system/api/targets/warm-images", admin, 200},
		{"/system/api/nope", admin, 404},
		{"/api/overview", admin, 404},
	} {
		code, body := get(t, plainClient, s.base+c.path, c.bearer)
		if code != c.want {
			t.Errorf("GET %s = %d, want %d: %s", c.path, code, c.want, body)
		}
	}
	_, overview := get(t, plainClient, s.base+"/system/api/overview", admin)
	if !strings.Contains(overview, "fake-host") {
		t.Errorf("the overview did not come from the docker CLI: %s", overview)
	}
	calls, _ := os.ReadFile(filepath.Join(s.docker.Dir, "calls.log"))
	if len(calls) == 0 {
		t.Error("the service never ran the docker CLI")
	}

	// An operator's new target is commissioned at the IdP and gets an onboarding token minted
	// with the service's own bearer.
	req, _ := http.NewRequest(http.MethodPost, s.base+"/system/api/targets", strings.NewReader(`{"name":"edge","slots":2}`))
	req.Header.Set("Authorization", "Bearer "+admin)
	req.Header.Set("Content-Type", "application/json")
	res, err := plainClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST target = %d %s", res.StatusCode, body)
	}
	if mints := s.onb.Mints(); len(mints) != 1 || mints[0]["label"] != "edge" {
		t.Errorf("onboarding mints = %v, want one for edge", mints)
	}

	// The durable listeners read qits-events with the service's own bearer: the logged workspace
	// release, queued while catching up, reaches the warm images once caught up.
	eventually(t, "qits-events read", func() bool { return s.events.Load() > 0 })
	eventually(t, "the released workspace image is warm", func() bool {
		_, warm := get(t, plainClient, s.base+"/system/api/targets/warm-images", admin)
		return strings.Contains(warm, "registry.example.test/qits/workspace:2026.1221.1")
	})
	eventually(t, "telemetry exported", func() bool { return s.metrics.Load() > 0 })
	// Let every short ticker fire at least once.
	time.Sleep(150 * time.Millisecond)

	cancel()
	if err := awaitReturn(t, done); err != nil {
		t.Fatalf("run after cancel = %v, want nil", err)
	}
	if _, err := plainClient.Get(s.base + "/system/q/health/ready"); err == nil {
		t.Error("the listener still answers after run returned")
	}
}

// The service without eventstream, telemetry or tickers: the dark configuration still serves.
func TestRunDarkWithoutEventstreamOrTelemetry(t *testing.T) {
	s := baseEnv(t)
	t.Setenv("QITS_EVENTSTREAM_ENABLED", "false")
	t.Setenv("QITS_TELEMETRY_ENABLED", "false")
	t.Setenv("QITS_TELEMETRY_ENDPOINT", "")
	t.Setenv("QITS_DOMAIN", "") // no telemetry endpoint derived either
	t.Setenv("QITS_SYSTEM_TARGETS_HEARTBEAT_INTERVAL", "0s")
	// No temporary directory for the docker registry credentials: a warning, not a stop.
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := launchRun(t, ctx, s)
	awaitReady(t, plainClient, s.base, done)
	if code, _ := get(t, plainClient, s.base+"/system/api/targets", s.idp.Mint(t, "qits:admin")); code != 200 {
		t.Errorf("targets = %d", code)
	}
	cancel()
	if err := awaitReturn(t, done); err != nil {
		t.Fatalf("run = %v", err)
	}
	if s.events.Load() != 0 {
		t.Error("a dark eventstream read qits-events")
	}
}

// An eventstream database that cannot be opened, or a qits-events address the bus refuses,
// leaves the service running without the bus.
func TestRunSurvivesABrokenEventstream(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
	}{
		{"database refused", map[string]string{}},
		{"events address refused", map[string]string{"QITS_EVENTS_URL": "ftp://events.example.test"}},
		{"schema refused", map[string]string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := baseEnv(t)
			if c.name == "database refused" {
				u, _ := url.Parse(os.Getenv("QITS_RESOURCE_EVENTSTREAM_URL"))
				u.Path = "/no_such_database"
				t.Setenv("QITS_RESOURCE_EVENTSTREAM_URL", u.String())
			}
			if c.name == "schema refused" {
				// An eventstream database whose schema_migrations is of another shape: adoption and
				// migration both fail and are reported, the service still starts.
				t.Setenv("QITS_RESOURCE_EVENTSTREAM_URL", emptyDatabase(t,
					`CREATE TABLE outbox_event (id int)`,
					`CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY)`))
			}
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := launchRun(t, ctx, s)
			awaitReady(t, plainClient, s.base, done)
			cancel()
			if err := awaitReturn(t, done); err != nil {
				t.Fatalf("run = %v", err)
			}
			if c.name != "schema refused" && s.events.Load() != 0 {
				t.Error("qits-events was read without a bus")
			}
		})
	}
}

func selfSigned(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "system.qits.example.test"},
		DNSNames:     []string{"system.qits.example.test", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// With the deployer's certificate the service also serves TLS, behind the direct ingress and its
// gate: the readiness probe stays open, the API wants a credential.
func TestRunServesTLSWithTheDeployersCertificate(t *testing.T) {
	s := baseEnv(t)
	certFile, keyFile := selfSigned(t)
	t.Setenv("QITS_TLS_CERT_FILE", certFile)
	t.Setenv("QITS_TLS_KEY_FILE", keyFile)
	t.Setenv("QITS_HTTPS_PORT", "0")
	t.Setenv("QITS_CERTIFICATES_CLIENT_URL", "https://127.0.0.1:1/certificates/api/public-certificate")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := launchRun(t, ctx, s)

	pool := x509.NewCertPool()
	pemBytes, _ := os.ReadFile(certFile)
	pool.AppendCertsFromPEM(pemBytes)
	tlsClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: "localhost"},
	}}
	awaitReady(t, tlsClient, s.secure, done)

	if code, _ := get(t, tlsClient, s.secure+"/system/api/overview", ""); code != 401 {
		t.Errorf("anonymous over TLS = %d, want 401", code)
	}
	if code, body := get(t, tlsClient, s.secure+"/system/api/targets", s.idp.Mint(t, "qits:admin")); code != 200 {
		t.Errorf("admin over TLS = %d %s", code, body)
	}
	// The plain listener serves too.
	if code, _ := get(t, plainClient, s.base+"/system/q/health/ready", ""); code != 200 {
		t.Errorf("plain readiness = %d", code)
	}
	cancel()
	if err := awaitReturn(t, done); err != nil {
		t.Fatalf("run = %v", err)
	}
}

// A deployment (qits-5566, `update_order: stop-first`): the stop waits for no open live stream, whose end
// would otherwise take the whole linger, and the owner's client follows the next process by itself.
func TestALiveStreamDelaysNoDeployment(t *testing.T) {
	s := baseEnv(t)
	certFile, keyFile := selfSigned(t)
	t.Setenv("QITS_TLS_CERT_FILE", certFile)
	t.Setenv("QITS_TLS_KEY_FILE", keyFile)
	t.Setenv("QITS_HTTPS_PORT", "0")
	t.Setenv("QITS_CERTIFICATES_CLIENT_URL", "https://127.0.0.1:1/certificates/api/public-certificate")
	pool := x509.NewCertPool()
	pemBytes, _ := os.ReadFile(certFile)
	pool.AppendCertsFromPEM(pemBytes)

	// One address for both processes, as the service's name is, and HTTP/2, as between services.
	var process atomic.Pointer[string]
	var protocol atomic.Int64
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, *process.Load())
		},
	}
	defer transport.CloseIdleConnections()
	bearer := s.idp.MintSub(t, "dev-qits-workspaces", "qits:system")
	owner, err := leases.New(leases.Options{URL: "https://localhost", Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+bearer)
		res, err := transport.RoundTrip(r)
		if err == nil {
			protocol.Store(int64(res.ProtoMajor))
		}
		return res, err
	})}})
	if err != nil {
		t.Fatal(err)
	}
	deploy := func() (stop func() time.Duration) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := launchRun(t, ctx, s)
		address := strings.TrimPrefix(s.secure, "https://")
		process.Store(&address)
		return func() time.Duration {
			began := time.Now()
			cancel()
			if err := awaitReturn(t, done); err != nil {
				t.Fatalf("run = %v", err)
			}
			return time.Since(began)
		}
	}

	stop := deploy()
	ready, lost, told := make(chan struct{}, 100), make(chan struct{}, 100), make(chan string, 100)
	following, leave := context.WithCancel(t.Context())
	followed := make(chan error, 1)
	go func() {
		followed <- owner.FollowLeases(following, leases.FollowOptions{
			Lease: func(l leases.Lease) { told <- l.OwnerRef },
			Ready: func() { ready <- struct{}{} },
			Lost:  func(error) { lost <- struct{}{} },
		})
	}()
	ask := func(ref string) {
		t.Helper()
		if _, err := owner.CreateLease(t.Context(), leases.CreateLease{SlotType: leases.SlotWorkspace, OwnerRef: ref,
			Spec: leases.LeaseSpec{Image: "registry.qits.example.invalid/qits/workspace:1", User: "1000", Project: "p-1"}}); err != nil {
			t.Fatal(err)
		}
		for {
			if got := within(t, told, "the lease "+ref+" on the stream"); got == ref {
				return
			}
		}
	}
	within(t, ready, "the stream of the first process")
	if got := protocol.Load(); got != 2 {
		t.Errorf("the stream runs over HTTP/%d, want 2", got)
	}
	ask("1")

	if took := stop(); took > 5*time.Second {
		t.Errorf("the open stream held the stop up for %s", took)
	}
	within(t, lost, "the end of the stream")
	stop = deploy()
	within(t, ready, "the stream of the next process")
	ask("2")

	leave()
	if err := within(t, followed, "the client's return"); err != nil {
		t.Error(err)
	}
	stop()
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func within[T any](t *testing.T, c <-chan T, what string) (got T) {
	t.Helper()
	select {
	case got = <-c:
	case <-time.After(20 * time.Second):
		t.Fatalf("never: %s", what)
	}
	return got
}

// The configurations the service refuses to start with, each named in the error.
func TestRunRefusesABadConfiguration(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T)
		want    string
	}{
		{"unreleased workspace image", func(t *testing.T) {
			t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE", "qits/qits-workspace")
		}, "QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE"},
		{"unreleased runner image", func(t *testing.T) {
			t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_IMAGE", "qits/runner")
		}, "QITS_SYSTEM_TARGETS_RUNNER_IMAGE"},
		{"a public Go module prefix", func(t *testing.T) {
			t.Setenv("QITS_GO_MODULE_PREFIX", "github.com")
		}, "QITS_GO_MODULE_PREFIX"},
		{"no idp client", func(t *testing.T) {
			t.Setenv("QITS_RESOURCE_IDP_CLIENT_ID", "")
		}, "no idp client configured"},
		{"half a certificate pair", func(t *testing.T) {
			cert, _ := selfSigned(t)
			t.Setenv("QITS_TLS_CERT_FILE", cert)
		}, "half a certificate pair"},
		{"no database configured", func(t *testing.T) {
			t.Setenv("QITS_RESOURCE_DB_URL", "")
		}, "open primary db"},
		{"database does not exist", func(t *testing.T) {
			u, _ := url.Parse(os.Getenv("QITS_RESOURCE_DB_URL"))
			u.Path = "/no_such_database"
			t.Setenv("QITS_RESOURCE_DB_URL", u.String())
		}, "open primary db"},
		{"migrations fail", func(t *testing.T) {
			t.Setenv("QITS_RESOURCE_DB_URL", emptyDatabase(t,
				`CREATE TABLE target (id int)`,
				`CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY)`))
		}, "apply migrations"},
		{"plain port taken", func(t *testing.T) {
			l, err := net.Listen("tcp", ":0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
			t.Setenv("QITS_HTTP_PORT", fmt.Sprint(l.Addr().(*net.TCPAddr).Port))
		}, "address already in use"},
		{"tls port taken", func(t *testing.T) {
			cert, key := selfSigned(t)
			t.Setenv("QITS_TLS_CERT_FILE", cert)
			t.Setenv("QITS_TLS_KEY_FILE", key)
			t.Setenv("QITS_CERTIFICATES_CLIENT_URL", "https://127.0.0.1:1/certificates/api/public-certificate")
			l, err := net.Listen("tcp", ":0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
			t.Setenv("QITS_HTTPS_PORT", fmt.Sprint(l.Addr().(*net.TCPAddr).Port))
		}, "address already in use"},
	} {
		t.Run(c.name, func(t *testing.T) {
			baseEnv(t)
			c.prepare(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err := run(ctx, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("run = %v, want an error containing %q", err, c.want)
			}
		})
	}
}

// start is main's shim: it answers 1 when run fails, and 0 when SIGTERM ends a running service.
func TestStartTurnsSignalsAndErrorsIntoExitCodes(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("QITS_RESOURCE_IDP_CLIENT_ID", "")
		if code := start(nil); code != 1 {
			t.Fatalf("start = %d, want 1", code)
		}
	})
	t.Run("terminated", func(t *testing.T) {
		s := baseEnv(t)
		t.Setenv("QITS_EVENTSTREAM_ENABLED", "false")
		t.Setenv("QITS_TELEMETRY_ENDPOINT", "")
		done := launch(t, s, start)
		awaitReady(t, plainClient, s.base, done)
		// An open live stream does not hold a deployment up (qits-5566).
		req, _ := http.NewRequest(http.MethodGet, s.base+"/system/api/live", nil)
		req.Header.Set("Authorization", "Bearer "+s.idp.MintSub(t, "an-operator", "qits:admin"))
		res, err := (&http.Client{}).Do(req)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("the live stream = %v, %v", res, err)
		}
		defer res.Body.Close()
		stopped := time.Now()
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := awaitReturn(t, done); code != 0 {
			t.Fatalf("start after SIGTERM = %d, want 0", code)
		}
		if took := time.Since(stopped); took > 5*time.Second {
			t.Fatalf("the open stream held the shutdown up for %s", took)
		}
	})
}
