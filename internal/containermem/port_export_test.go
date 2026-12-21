package containermem

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"qits.wohlben.eu/qits-integrations-golib/telemetry"
)

type staticTokens struct {
	tok string
	err error
}

func (s staticTokens) Token(context.Context) (string, error) { return s.tok, s.err }

type recordingTransport struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req, Header: http.Header{}}, nil
}

// swapDefaultTransport routes what bearer hands on to http.DefaultTransport into rec.
func swapDefaultTransport(t *testing.T) *recordingTransport {
	t.Helper()
	rec := &recordingTransport{}
	old := http.DefaultTransport
	http.DefaultTransport = rec
	t.Cleanup(func() { http.DefaultTransport = old })
	return rec
}

func TestNewExporterWithoutAnEndpointAnswersErrNoEndpoint(t *testing.T) {
	t.Setenv("QITS_TELEMETRY_ENDPOINT", "")
	t.Setenv("QITS_DOMAIN", "")
	exp, err := NewExporter(context.Background(), "", nil)
	if !errors.Is(err, telemetry.ErrNoEndpoint) || exp != nil {
		t.Fatalf("NewExporter = %v, %v; want nil, ErrNoEndpoint", exp, err)
	}
}

func TestNewExporterSendsToV1Metrics(t *testing.T) {
	var mu sync.Mutex
	var paths, auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// The endpoint from the environment, and an http one: not a platform host, so no bearer.
	t.Setenv("QITS_TELEMETRY_ENDPOINT", srv.URL+"/otel/")
	t.Setenv("QITS_DOMAIN", "example.test")
	exp, err := NewExporter(context.Background(), "", staticTokens{tok: "secret"})
	if err != nil {
		t.Fatalf("NewExporter: %v", err)
	}
	rm := &metricdata.ResourceMetrics{
		Resource: resource.Empty(),
		ScopeMetrics: []metricdata.ScopeMetrics{{
			Scope: instrumentation.Scope{Name: scopeName},
			Metrics: []metricdata.Metrics{{
				Name: "container.memory.usage",
				Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{Value: 1, Time: time.Now()}}},
			}},
		}},
	}
	if err := exp.Export(context.Background(), rm); err != nil {
		t.Fatalf("Export: %v", err)
	}
	_ = exp.Shutdown(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/otel/v1/metrics" {
		t.Fatalf("paths = %v, want [/otel/v1/metrics]", paths)
	}
	if auths[0] != "" {
		t.Errorf("a non-platform endpoint got the bearer %q", auths[0])
	}

	// Without tokens the plain client is used, given an explicit endpoint.
	if _, err := NewExporter(context.Background(), srv.URL, nil); err != nil {
		t.Errorf("NewExporter without tokens: %v", err)
	}
}

func TestBearerGoesOnlyToThePlatform(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	rec := swapDefaultTransport(t)
	b := bearer{tokens: staticTokens{tok: "tok-1"}}

	req := httptest.NewRequest(http.MethodPost, "https://observability.qits.example.test/v1/metrics", strings.NewReader("x"))
	if _, err := b.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip platform: %v", err)
	}
	if got := rec.reqs[0].Header.Get("Authorization"); got != "Bearer tok-1" {
		t.Errorf("platform host Authorization = %q, want Bearer tok-1", got)
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("the caller's request was modified instead of cloned")
	}

	for _, u := range []string{
		"http://observability.qits.example.test/v1/metrics",
		"https://public.qits.example.test/v1/metrics",
		"https://evil.example.com/v1/metrics",
	} {
		req := httptest.NewRequest(http.MethodPost, u, nil)
		if _, err := b.RoundTrip(req); err != nil {
			t.Fatalf("RoundTrip %s: %v", u, err)
		}
		last := rec.reqs[len(rec.reqs)-1]
		if got := last.Header.Get("Authorization"); got != "" {
			t.Errorf("%s got the bearer %q", u, got)
		}
	}
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

func TestBearerWithoutATokenFailsAndClosesTheBody(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	rec := swapDefaultTransport(t)
	b := bearer{tokens: staticTokens{err: errors.New("idp down")}}
	body := &closeTracker{Reader: strings.NewReader("x")}
	req := httptest.NewRequest(http.MethodPost, "https://observability.qits.example.test/v1/metrics", nil)
	req.Body = body
	_, err := b.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "no bearer") || !strings.Contains(err.Error(), "idp down") {
		t.Fatalf("err = %v, want a no-bearer error wrapping the cause", err)
	}
	if !body.closed {
		t.Error("the request body was not closed")
	}
	if len(rec.reqs) != 0 {
		t.Error("a request without its bearer was sent")
	}
	// And without a body at all it fails the same way.
	req2 := httptest.NewRequest(http.MethodGet, "https://observability.qits.example.test/v1/metrics", nil)
	req2.Body = nil
	if _, err := b.RoundTrip(req2); err == nil {
		t.Error("no error without a body")
	}
}

// scriptDocker answers each docker subcommand from a table.
type scriptDocker struct {
	answers map[string]string
	errs    map[string]error
}

func (s *scriptDocker) Binary() string { return "docker" }

func (s *scriptDocker) Run(_ context.Context, argv []string) (string, error) {
	if err := s.errs[argv[1]]; err != nil {
		return "", err
	}
	return s.answers[argv[1]], nil
}

func TestHostTreeOfNothingIsNoTree(t *testing.T) {
	if HostTree("") {
		t.Error("HostTree(\"\") = true")
	}
}

func TestTickPassesOnDockerFailures(t *testing.T) {
	root := t.TempDir()
	tree(t, root)
	for _, c := range []struct {
		name    string
		docker  *scriptDocker
		wantErr string
	}{
		{"ps fails", &scriptDocker{errs: map[string]error{"ps": errors.New("daemon gone")}}, "daemon gone"},
		{"inspect fails", &scriptDocker{answers: map[string]string{"ps": javaID + "\n"}, errs: map[string]error{"inspect": errors.New("no such object")}}, "no such object"},
		{"inspect answers no array", &scriptDocker{answers: map[string]string{"ps": javaID + "\n", "inspect": "Error: nothing"}}, "no JSON array"},
		{"inspect answers bad JSON", &scriptDocker{answers: map[string]string{"ps": javaID + "\n", "inspect": "[{"}}, "docker inspect"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Sampler{Docker: c.docker, Exporter: &fakeExporter{}, Root: root}
			n, err := s.Tick(context.Background())
			if err == nil || !strings.Contains(err.Error(), c.wantErr) || n != 0 {
				t.Fatalf("Tick = %d, %v; want error containing %q", n, err, c.wantErr)
			}
		})
	}
}

func TestTickForgetsEverythingWhenNothingIsListed(t *testing.T) {
	root := t.TempDir()
	cgroup(t, root, javaID, map[string]string{"memory.current": "1", "memory.peak": "2"})
	docker := &fakeDocker{listed: []string{javaID}, inspected: []inspected{svc(javaID, "qits-a", "", "qits/a:1", true, false, time.Time{})}}
	s := &Sampler{Docker: docker, Exporter: &fakeExporter{}, Root: root, Now: func() time.Time { return now }}
	if n, err := s.Tick(context.Background()); err != nil || n != 1 {
		t.Fatalf("first Tick = %d, %v", n, err)
	}
	docker.listed = nil
	if n, err := s.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("empty Tick = %d, %v", n, err)
	}
	if len(s.known) != 0 {
		t.Errorf("known = %v after an empty listing", s.known)
	}
}

func TestTickSkipsWhatItCannotRead(t *testing.T) {
	root := t.TempDir()
	tree(t, root)
	// goID has a cgroup directory but no memory files in it.
	cgroup(t, root, goID, map[string]string{})
	unlabelled := svc(strayID, "stray", "", "x:1", true, false, time.Time{})
	unlabelled.Config.Labels = nil
	docker := &fakeDocker{
		listed: []string{javaID, goID, strayID},
		inspected: []inspected{
			svc(javaID, "qits-nocgroup", "", "qits/a:1", true, false, time.Time{}),
			svc(goID, "qits-empty", "", "qits/b:1", true, false, time.Time{}),
			unlabelled,
		},
	}
	exp := &fakeExporter{}
	var logs strings.Builder
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&logs, nil))}
	for range 2 {
		if n, err := s.Tick(context.Background()); err != nil || n != 0 {
			t.Fatalf("Tick = %d, %v; want nothing exported", n, err)
		}
	}
	if len(exp.got) != 0 {
		t.Errorf("exported %d resources", len(exp.got))
	}
	if c := strings.Count(logs.String(), "no cgroup found for a service container"); c != 1 {
		t.Errorf("warned %d times about the missing cgroup, want once:\n%s", c, logs.String())
	}
	if _, ok := s.known[strayID]; ok {
		t.Error("an unlabelled container was tracked")
	}
	if k := s.known[goID]; k == nil || k.dir != "" {
		t.Errorf("a cgroup with no memory files kept its dir: %+v", k)
	}
}

// A container docker reports finished after the sampler's clock (clock skew) is stamped no
// later than now, and one started in the future starts now.
func TestAFutureStampIsClampedToNow(t *testing.T) {
	root := t.TempDir()
	tree(t, root)
	dead := svc(deadID, "qits-skewed", "", "qits/a:1", false, true, now.Add(time.Minute))
	dead.State.StartedAt = now.Add(time.Hour).Format(time.RFC3339Nano)
	docker := &fakeDocker{listed: []string{deadID}, inspected: []inspected{dead}}
	exp := &fakeExporter{}
	s := &Sampler{Docker: docker, Exporter: exp, Root: root, Now: func() time.Time { return now }}
	if n, err := s.Tick(context.Background()); err != nil || n != 1 {
		t.Fatalf("Tick = %d, %v", n, err)
	}
	if got := pointTime(exp.got[0]); !got.Equal(now) {
		t.Errorf("stamp = %v, want now %v", got, now)
	}
	if ev := events(exp.got[0]); ev["oom_kill"] != 1 {
		t.Errorf("oom_kill = %d, want 1", ev["oom_kill"])
	}
}
