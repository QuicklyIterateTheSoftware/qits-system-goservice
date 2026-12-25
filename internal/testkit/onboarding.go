package testkit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"crypto/ed25519"

	"qits.wohlben.eu/qits-integrations-golib/downloadkey"
)

// SuiteTokenKey is the download key (qits-5197) every token of the fake carries: signed with the
// seed 0x00..0x1f, key id 0x10..0x1f, valid to 2100-01-01. It is a test key, issued by nobody.
var SuiteTokenKey = func() string {
	seed := make([]byte, ed25519.SeedSize)
	var id [16]byte
	for i := range seed {
		seed[i] = byte(i)
	}
	for i := range id {
		id[i] = byte(0x10 + i)
	}
	return downloadkey.Issue(ed25519.NewKeyFromSeed(seed), id, time.Unix(4102444800, 0))
}()

// SuiteToken is the n-th token of the fake: qits_onb_t_<key>~suite-<n, zero-padded to 37>.
func SuiteToken(n int) string { return fmt.Sprintf("qits_onb_t_%s~suite-%037d", SuiteTokenKey, n) }

// Onboarding is a fake qits-onboarding (qits-4232): POST /onboarding/api/tokens mints a TARGET
// token, DELETE /onboarding/api/tokens/{id} revokes one, answering as the real service does (201,
// 200, 409 not-active, 404). Its tokens are deterministic, qits_onb_t_<key>~suite-<n, zero-padded>, and
// its ids 00000000-0000-4000-9000-<n>, counted from 1 again after Reset. Down makes every call
// answer 503, as an unreachable qits-onboarding would to the client.
type Onboarding struct {
	URL string
	srv *httptest.Server

	mu      sync.Mutex
	n       int
	down    bool
	tokens  map[string]*OnboardingToken
	revoked []string
	mints   []map[string]any
	// CheckTarget, when set, is the real service's call back to qits-system: a target it reports
	// missing answers 400, as qits-onboarding answers a TARGET mint for a target it cannot find.
	CheckTarget func(targetID string) bool
}

// OnboardingToken is one token the fake minted.
type OnboardingToken struct {
	ID       string
	Token    string
	TargetID string
	Label    string
	Active   bool
}

// NewOnboarding starts a fake qits-onboarding for the duration of t.
func NewOnboarding(t testing.TB) *Onboarding {
	t.Helper()
	o := &Onboarding{tokens: map[string]*OnboardingToken{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /onboarding/api/tokens", o.mint)
	mux.HandleFunc("DELETE /onboarding/api/tokens/{id}", o.revoke)
	o.srv = httptest.NewServer(mux)
	o.URL = o.srv.URL
	t.Cleanup(o.srv.Close)
	return o
}

func (o *Onboarding) mint(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down {
		writeOnboardingError(w, http.StatusServiceUnavailable, "down", "the fake qits-onboarding is down")
		return
	}
	if r.Header.Get("Authorization") == "" {
		writeOnboardingError(w, http.StatusUnauthorized, "unauthorized", "no bearer")
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["kind"] != "TARGET" {
		writeOnboardingError(w, http.StatusBadRequest, "bad-request", "not a TARGET mint")
		return
	}
	o.mints = append(o.mints, body)
	if o.CheckTarget != nil && !o.CheckTarget(fmt.Sprint(body["targetId"])) {
		writeOnboardingError(w, http.StatusBadRequest, "bad-request", "qits-system knows no target "+fmt.Sprint(body["targetId"]))
		return
	}
	o.n++
	tok := &OnboardingToken{
		ID:       fmt.Sprintf("00000000-0000-4000-9000-%012d", o.n),
		Token:    SuiteToken(o.n),
		TargetID: fmt.Sprint(body["targetId"]),
		Label:    fmt.Sprint(body["label"]),
		Active:   true,
	}
	o.tokens[tok.ID] = tok
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": tok.ID, "kind": "TARGET", "label": tok.Label, "state": "ACTIVE",
		"expiresAt": "2026-01-01T00:00:00Z", "token": tok.Token,
		"pageUrl":   "https://public.qits.wohlben.eu/onboarding/#t=" + tok.Token,
		"redeemUrl": "https://public.qits.wohlben.eu/onboarding/redeem",
		"line":      "curl -fsSL https://public.qits.wohlben.eu/onboarding | sudo env QITS_ONBOARDING_TOKEN=" + tok.Token + " sh",
	})
}

func (o *Onboarding) revoke(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down {
		writeOnboardingError(w, http.StatusServiceUnavailable, "down", "the fake qits-onboarding is down")
		return
	}
	id := r.PathValue("id")
	tok, ok := o.tokens[id]
	switch {
	case !ok:
		writeOnboardingError(w, http.StatusNotFound, "not-found", "no token with this id")
		return
	case !tok.Active:
		writeOnboardingError(w, http.StatusConflict, "not-active", "only an ACTIVE token can be revoked; this one is REVOKED")
		return
	}
	tok.Active = false
	o.revoked = append(o.revoked, id)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "kind": "TARGET", "state": "REVOKED"})
}

func writeOnboardingError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "detail": detail})
}

// SetDown makes the fake answer every call with 503 (true) or serve again (false).
func (o *Onboarding) SetDown(down bool) {
	o.mu.Lock()
	o.down = down
	o.mu.Unlock()
}

// Token is the token the fake minted with id, if any.
func (o *Onboarding) Token(id string) (OnboardingToken, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tokens[id]
	if !ok {
		return OnboardingToken{}, false
	}
	return *t, true
}

// Spend marks the token id no longer active, as a redeem does: revoking it then answers 409.
func (o *Onboarding) Spend(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if t, ok := o.tokens[id]; ok {
		t.Active = false
	}
}

// Revoked are the ids revoked, in order.
func (o *Onboarding) Revoked() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.revoked...)
}

// Mints are the mint bodies received, in order.
func (o *Onboarding) Mints() []map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]map[string]any(nil), o.mints...)
}

// Reset forgets every token and counts from 1 again; the fake serves again.
func (o *Onboarding) Reset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.n = 0
	o.down = false
	o.tokens = map[string]*OnboardingToken{}
	o.revoked = nil
	o.mints = nil
	o.CheckTarget = nil
}
