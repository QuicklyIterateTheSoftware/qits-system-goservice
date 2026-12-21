package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/auth"
)

func okHandler(hit *int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hit++
		w.WriteHeader(http.StatusTeapot)
	})
}

func TestWrapWithNothingPassesThrough(t *testing.T) {
	hits := 0
	h := Wrap(okHandler(&hits), Options{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/system/api/hosts", nil))
	if rec.Code != http.StatusTeapot || hits != 1 {
		t.Fatalf("bare Wrap must not intercept: code=%d hits=%d", rec.Code, hits)
	}
}

// IngressCallersTest.onlyHealthIsAnonymous: the gate opens the probes and nothing else.
func TestWrapGateOnlyHealthIsAnonymous(t *testing.T) {
	hits := 0
	gate := &auth.Normalizer{Validator: &auth.Validator{IdpURL: "http://127.0.0.1:1"}, IdpURL: "http://127.0.0.1:1", Domain: "wohlben.eu"}
	h := Wrap(okHandler(&hits), Options{Gate: gate})

	if len(gate.HealthPaths) != len(HealthPaths) {
		t.Fatalf("gate health paths = %v, want %v", gate.HealthPaths, HealthPaths)
	}
	for _, p := range HealthPaths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s anonymous: code %d, want it to reach the handler", p, rec.Code)
		}
	}
	before := hits
	for _, p := range []string{"/system/api/hosts", "/system/q/health/other", "/system/q/openapi"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous: code %d, want 401", p, rec.Code)
		}
	}
	if hits != before {
		t.Fatalf("a refused request reached the handler")
	}
	// The package list is copied, not aliased.
	gate.HealthPaths[0] = "/mutated"
	if HealthPaths[0] != "/system/q/health" {
		t.Fatalf("Wrap aliased the package HealthPaths slice")
	}
}

func TestWrapSessionGateDefaultsToSwaggerAndOpenAPI(t *testing.T) {
	hits := 0
	sess := &auth.SessionGate{
		Client: &auth.ClientCredentials{ClientID: "dev-qits-system", ClientSecret: "s"},
		IdpURL: "http://127.0.0.1:1",
		Domain: "wohlben.eu",
	}
	h := Wrap(okHandler(&hits), Options{Session: sess})
	if len(sess.Paths) != len(SessionPaths) || sess.Paths[0] != SessionPaths[0] {
		t.Fatalf("session paths = %v, want %v", sess.Paths, SessionPaths)
	}
	// A path outside the gated set goes straight through.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/system/api/hosts", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("ungated path: code %d", rec.Code)
	}
	// A cookie-less browser on swagger is not let through.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/system/q/swagger-ui", nil))
	if rec.Code == http.StatusTeapot {
		t.Fatalf("swagger without a session reached the handler")
	}

	// Paths the caller set are kept.
	own := &auth.SessionGate{
		Client: &auth.ClientCredentials{ClientID: "a", ClientSecret: "b"},
		IdpURL: "http://127.0.0.1:1",
		Domain: "wohlben.eu",
		Paths:  []string{"/custom"},
	}
	Wrap(okHandler(&hits), Options{Session: own})
	if len(own.Paths) != 1 || own.Paths[0] != "/custom" {
		t.Fatalf("Wrap overrode configured session paths: %v", own.Paths)
	}
}

func TestWrapCORSAnswersAPreflightFromThePlatformDomain(t *testing.T) {
	hits := 0
	h := Wrap(okHandler(&hits), Options{CORS: true, Domain: "wohlben.eu"})
	req := httptest.NewRequest(http.MethodOptions, "/system/api/hosts", nil)
	req.Header.Set("Origin", "https://landing.qits.wohlben.eu")
	req.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight code %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://landing.qits.wohlben.eu" {
		t.Fatalf("allow-origin %q", got)
	}
	if hits != 0 {
		t.Fatalf("a preflight reached the handler")
	}
}
