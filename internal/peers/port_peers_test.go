package peers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

type recorded struct {
	Method, Path, Auth string
	Body               map[string]any
}

// peer is an httptest server that records requests and answers through fn.
type peer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
}

func newPeer(t *testing.T, fn func(w http.ResponseWriter, r *http.Request)) *peer {
	t.Helper()
	p := &peer{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec := recorded{Method: r.Method, Path: r.URL.EscapedPath(), Auth: r.Header.Get("Authorization")}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &rec.Body)
		}
		p.mu.Lock()
		p.reqs = append(p.reqs, rec)
		p.mu.Unlock()
		fn(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *peer) requests() []recorded {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]recorded(nil), p.reqs...)
}

func answer(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func bearer(v string) BearerSource {
	return func(context.Context) (string, error) { return v, nil }
}

func failingBearer(context.Context) (string, error) { return "", errors.New("no token") }

func commissioner(url string) *Commissioner {
	c := NewCommissioner(url+"/", " dev-qits-system ", " s3cr3t ", nil, nil)
	c.patience = 0
	return c
}

func badGateway(t *testing.T, err error) *syserr.Error {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != http.StatusBadGateway || se.Code != syserr.CommissionFailed {
		t.Fatalf("want 502 COMMISSION_FAILED, got %v", err)
	}
	return se
}

// --- Commissioner ---

func TestCommissionerEnabledAndBasicAuth(t *testing.T) {
	var nilC *Commissioner
	if nilC.Enabled() {
		t.Fatal("nil commissioner enabled")
	}
	if NewCommissioner("", "a", "b", nil, nil).Enabled() || NewCommissioner("http://x", "a", " ", nil, nil).Enabled() {
		t.Fatal("half-configured commissioner enabled")
	}
	c := NewCommissioner(" http://idp/ ", " id ", " sec ", nil, nil)
	if !c.Enabled() || c.idpURL != "http://idp" || c.httpClient.Timeout != 10*time.Second {
		t.Fatalf("%+v", c)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("id:sec"))
	if c.basicHeader() != want {
		t.Fatalf("basic %q", c.basicHeader())
	}
}

func TestRegistrationToken(t *testing.T) {
	p := newPeer(t, answer(201, `{"tokenId":"tok-1","token":"qits_tok_abc","subject":"sub-1"}`))
	c := commissioner(p.URL)
	got, err := c.RegistrationToken(context.Background(), "target-1")
	if err != nil || got != (IssuedToken{TokenID: "tok-1", Token: "qits_tok_abc", Subject: "sub-1"}) {
		t.Fatalf("%+v %v", got, err)
	}
	r := p.requests()[0]
	if r.Method != "POST" || r.Path != "/api/tokens" || !strings.HasPrefix(r.Auth, "Basic ") ||
		r.Body["contextKind"] != RegistrationKind || r.Body["contextId"] != "target-1" {
		t.Fatalf("%+v", r)
	}

	incomplete := commissioner(newPeer(t, answer(200, `{"tokenId":"t"}`)).URL)
	_, err = incomplete.RegistrationToken(context.Background(), "target-1")
	if !strings.Contains(badGateway(t, err).Message, "incomplete body") {
		t.Fatal(err)
	}
	_, err = NewCommissioner("", "", "", nil, nil).RegistrationToken(context.Background(), "t")
	if !strings.Contains(badGateway(t, err).Message, "no idp client secret configured") {
		t.Fatal(err)
	}
	refused := commissioner(newPeer(t, answer(403, `forbidden`)).URL)
	_, err = refused.RegistrationToken(context.Background(), "t")
	if !strings.Contains(badGateway(t, err).Message, "qits-idp answered 403: forbidden") {
		t.Fatal(err)
	}
}

func TestRunnerAndMirrorClients(t *testing.T) {
	p := newPeer(t, answer(201, `{"clientId":"c-1","secret":"sss"}`))
	c := commissioner(p.URL)
	rc, err := c.RunnerClient(context.Background(), "t1")
	if err != nil || rc != (RunnerClient{ClientID: "c-1", Secret: "sss"}) {
		t.Fatalf("%+v %v", rc, err)
	}
	if b := p.requests()[0].Body; b["contextKind"] != RunnerKind || b["contextId"] != "t1" || p.requests()[0].Path != "/api/clients" {
		t.Fatalf("%+v", p.requests()[0])
	}

	rc, err = c.NodeMirrorClient(context.Background(), "t2")
	if err != nil || rc.ClientID != "c-1" {
		t.Fatalf("%+v %v", rc, err)
	}
	if p.requests()[1].Body["contextKind"] != NodeMirrorKind {
		t.Fatalf("%+v", p.requests()[1])
	}
	// In flight until settled; settles are counted.
	if !c.CommissioningNodeMirror("t2") {
		t.Fatal("mirror not in flight")
	}
	_, _ = c.NodeMirrorClient(context.Background(), "t2")
	c.NodeMirrorSettled("t2")
	if !c.CommissioningNodeMirror("t2") {
		t.Fatal("one settle cleared two in-flight commissions")
	}
	c.NodeMirrorSettled("t2")
	if c.CommissioningNodeMirror("t2") {
		t.Fatal("still in flight after both settled")
	}
	c.NodeMirrorSettled("never") // no panic, no negative count
	if c.CommissioningNodeMirror("never") {
		t.Fatal("phantom")
	}

	// A failed mirror commission settles itself.
	bad := commissioner(newPeer(t, answer(200, `{"clientId":"x"}`)).URL)
	_, err = bad.NodeMirrorClient(context.Background(), "t3")
	if !strings.Contains(badGateway(t, err).Message, "incomplete body") || bad.CommissioningNodeMirror("t3") {
		t.Fatalf("%v in-flight=%v", err, bad.CommissioningNodeMirror("t3"))
	}
	_, err = NewCommissioner("", "", "", nil, nil).RunnerClient(context.Background(), "t")
	badGateway(t, err)
	garbled := commissioner(newPeer(t, answer(200, `not json`)).URL)
	_, err = garbled.RunnerClient(context.Background(), "t")
	badGateway(t, err)
}

func TestCommissionRetriesTransientIdpFailures(t *testing.T) {
	var n atomic.Int32
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			answer(503, `starting`)(w, r)
			return
		}
		answer(201, `{"clientId":"c","secret":"s"}`)(w, r)
	})
	c := commissioner(p.URL)
	c.patience = 5 * time.Second
	rc, err := c.RunnerClient(context.Background(), "t")
	if err != nil || rc.ClientID != "c" || n.Load() != 2 {
		t.Fatalf("%+v %v calls=%d", rc, err, n.Load())
	}

	// A non-retryable refusal is not retried.
	n.Store(0)
	q := newPeer(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); answer(400, `bad`)(w, r) })
	c = commissioner(q.URL)
	c.patience = 5 * time.Second
	if _, err := c.RunnerClient(context.Background(), "t"); err == nil || n.Load() != 1 {
		t.Fatalf("400 retried: calls=%d err=%v", n.Load(), err)
	}

	// A cancelled context stops the wait between attempts.
	down := newPeer(t, answer(401, `nope`))
	c = commissioner(down.URL)
	c.patience = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = c.RunnerClient(ctx, "t")
	badGateway(t, err)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("retry ignored cancellation: %v", time.Since(start))
	}

	// An unreachable idp is a transport error, retryable, and ends past patience.
	_, err = commissioner("http://127.0.0.1:1").RunnerClient(context.Background(), "t")
	badGateway(t, err)
}

func TestDecommissionAndDeleteToken(t *testing.T) {
	for status, want := range map[int]bool{204: true, 200: true, 404: true, 500: false, 403: false} {
		p := newPeer(t, answer(status, ``))
		c := commissioner(p.URL)
		if got := c.DecommissionClient(context.Background(), "client/1"); got != want {
			t.Errorf("status %d: %v", status, got)
		}
		if got := c.DeleteToken(context.Background(), "tok"); got != want {
			t.Errorf("token status %d: %v", status, got)
		}
		reqs := p.requests()
		if reqs[0].Method != "DELETE" || reqs[0].Path != "/api/clients/client%2F1" || reqs[1].Path != "/api/tokens/tok" {
			t.Fatalf("%+v", reqs)
		}
	}
	c := commissioner("http://127.0.0.1:1")
	if c.DecommissionClient(context.Background(), " ") {
		t.Fatal("blank id")
	}
	if c.DeleteToken(context.Background(), "x") {
		t.Fatal("unreachable idp answered true")
	}
	if NewCommissioner("", "", "", nil, nil).DeleteToken(context.Background(), "x") {
		t.Fatal("disabled")
	}
}

func TestLiveClientsAndTokens(t *testing.T) {
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/clients":
			answer(200, `[{"clientId":"a","contextKind":"target-runner","contextId":"t1"},
				{"clientId":"b","contextKind":"node-mirror","contextId":"t2"},
				{"clientId":"","contextKind":"target-runner"}]`)(w, r)
		case "/api/tokens":
			answer(200, `[{"tokenId":"k1","contextKind":"target-runner-registration","contextId":"t1","createdAt":"2026-12-01T10:00:00.5Z"},
				{"tokenId":"k2","createdAt":"yesterday"},{"tokenId":""}]`)(w, r)
		}
	})
	c := commissioner(p.URL)
	clients, ok := c.LiveClients(context.Background(), RunnerKind)
	if !ok || len(clients) != 1 || clients[0] != (LiveClient{ClientID: "a", ContextKind: RunnerKind, ContextID: "t1"}) {
		t.Fatalf("%+v %v", clients, ok)
	}
	tokens, ok := c.LiveTokens(context.Background())
	if !ok || len(tokens) != 2 || tokens[0].TokenID != "k1" || tokens[0].CreatedAt == nil ||
		!tokens[0].CreatedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 5e8, time.UTC)) || tokens[1].CreatedAt != nil {
		t.Fatalf("%+v %v", tokens, ok)
	}

	for name, fn := range map[string]func(http.ResponseWriter, *http.Request){
		"500":     answer(500, `[]`),
		"garbled": answer(200, `{`),
	} {
		c := commissioner(newPeer(t, fn).URL)
		if _, ok := c.LiveClients(context.Background(), RunnerKind); ok {
			t.Errorf("%s: clients ok", name)
		}
		if _, ok := c.LiveTokens(context.Background()); ok {
			t.Errorf("%s: tokens ok", name)
		}
	}
	if _, ok := commissioner("http://127.0.0.1:1").LiveTokens(context.Background()); ok {
		t.Fatal("unreachable")
	}
	if _, ok := NewCommissioner("", "", "", nil, nil).LiveClients(context.Background(), RunnerKind); ok {
		t.Fatal("disabled")
	}
}

func TestBadURLsFailFast(t *testing.T) {
	c := commissioner("http://bad host")
	_, err := c.RunnerClient(context.Background(), "t")
	badGateway(t, err)
	if c.DeleteToken(context.Background(), "x") {
		t.Fatal("delete with a bad url")
	}
	if _, ok := c.LiveTokens(context.Background()); ok {
		t.Fatal("list with a bad url")
	}
	pc := NewProjectsClient("http://bad host", nil, nil, nil)
	if _, err := pc.ProjectSlug(context.Background(), "p"); err == nil {
		t.Fatal("project")
	}
	if _, err := pc.OpenIssue(context.Background(), "p", "t", "d"); err == nil {
		t.Fatal("open")
	}
	if err := pc.ResolveIssue(context.Background(), "q", "r"); err == nil {
		t.Fatal("resolve")
	}
	if _, err := NewEgressClient("http://bad host", nil, nil, nil).ClaudeCredential(context.Background()); err == nil {
		t.Fatal("egress")
	}
	oc := NewOnboardingClient("http://bad host", nil, nil, nil)
	if _, err := oc.MintTargetToken(context.Background(), "t", "l"); err == nil {
		t.Fatal("mint")
	}
	if err := oc.RevokeToken(context.Background(), "t"); err == nil {
		t.Fatal("revoke")
	}
}

// --- ProjectsClient ---

// aProject answers GET /projects/{id} for the given id -> slug pairs, and 404 for any other id. The
// answer names no id: nothing may read one (qits-4963).
func aProject(slugs map[string]string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		slug, ok := slugs[strings.TrimPrefix(r.URL.Path, "/projects/api/projects/")]
		if !ok {
			answer(404, `{"message":"Project not found"}`)(w, r)
			return
		}
		answer(200, `{"project":{"slug":"`+slug+`"}}`)(w, r)
	}
}

func TestSlugOfAsksForOneProjectAndKeepsItsSlug(t *testing.T) {
	ctx := context.Background()
	p := newPeer(t, aProject(map[string]string{"p1": "qits", "p3": "tools"}))
	pc := NewProjectsClient(p.URL+"/projects/", bearer("Bearer sys"), nil, nil)
	for range 2 {
		if got := pc.SlugOf(ctx, "p3"); got != "tools" || len(p.requests()) != 1 {
			t.Fatalf("slug %q after %d calls", got, len(p.requests()))
		}
	}
	if r := p.requests()[0]; r.Method != "GET" || r.Path != "/projects/api/projects/p3" || r.Auth != "Bearer sys" {
		t.Fatalf("%+v", r)
	}

	// No such project: asked for again only after a minute, and no other project waits for it.
	for range 2 {
		if got := pc.SlugOf(ctx, "gone"); got != "" || len(p.requests()) != 2 {
			t.Fatalf("gone %q after %d calls", got, len(p.requests()))
		}
	}
	if got := pc.SlugOf(ctx, "p1"); got != "qits" || len(p.requests()) != 3 {
		t.Fatalf("another project %q after %d calls", got, len(p.requests()))
	}
	pc.unknown["gone"] = time.Now().Add(-unknownProjectFor)
	pc.unknown["older"] = time.Now().Add(-unknownProjectFor)
	if pc.SlugOf(ctx, "gone"); len(p.requests()) != 4 || len(pc.unknown) != 1 {
		t.Fatalf("after a minute: %d calls, unknown %v", len(p.requests()), pc.unknown)
	}

	var nilPC *ProjectsClient
	if nilPC.SlugOf(ctx, "p1") != "" || pc.SlugOf(ctx, "") != "" || NewProjectsClient("", nil, nil, nil).SlugOf(ctx, "p1") != "" {
		t.Fatal("nil, empty or unconfigured")
	}
}

func TestSlugOfPausesAfterAFailureAndKeepsWhatItKnows(t *testing.T) {
	ctx := context.Background()
	var down atomic.Bool
	up := aProject(map[string]string{"p1": "qits", "p2": "tools"})
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			answer(503, ``)(w, r)
			return
		}
		up(w, r)
	})
	pc := NewProjectsClient(p.URL+"/projects/api", bearer(""), nil, nil)
	pc.SlugOf(ctx, "p1")
	if p.requests()[0].Auth != "" {
		t.Fatal("an empty bearer set a header")
	}
	down.Store(true)
	for range 3 {
		if got := pc.SlugOf(ctx, "p2"); got != "" || len(p.requests()) != 2 {
			t.Fatalf("down: %q after %d calls", got, len(p.requests()))
		}
	}
	if got := pc.SlugOf(ctx, "p1"); got != "qits" {
		t.Fatalf("a known slug while down: %q", got)
	}
	down.Store(false)
	pc.failed = time.Now().Add(-projectsFailedFor)
	if got := pc.SlugOf(ctx, "p2"); got != "tools" {
		t.Fatalf("up again: %q", got)
	}

	// A caller that left says nothing about qits-projects.
	left, cancel := context.WithCancel(ctx)
	cancel()
	pc = NewProjectsClient(p.URL+"/projects/api", bearer(""), nil, nil)
	if pc.SlugOf(left, "p2") != "" || pc.SlugOf(ctx, "p2") != "tools" {
		t.Fatal("a cancelled caller paused the others")
	}
}

func TestProjectSlugRefusals(t *testing.T) {
	ctx := context.Background()
	if _, err := (*ProjectsClient)(nil).ProjectSlug(ctx, "p"); err == nil || !strings.Contains(err.Error(), "no address") {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ body, want string }{
		"garbled": {`[`, "EOF"},
		"no slug": {`{"project":{"slug":""}}`, "without a slug"},
	} {
		if _, err := NewProjectsClient(newPeer(t, answer(200, c.body)).URL, nil, nil, nil).ProjectSlug(ctx, "p"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := NewProjectsClient(newPeer(t, answer(403, ``)).URL, nil, nil, nil).ProjectSlug(ctx, "p"); err == nil || !strings.Contains(err.Error(), "answered 403") {
		t.Fatal(err)
	}
	if _, err := NewProjectsClient("http://127.0.0.1:1", nil, nil, nil).ProjectSlug(ctx, "p"); err == nil {
		t.Fatal("unreachable")
	}
	if _, err := NewProjectsClient("http://x", failingBearer, nil, nil).ProjectSlug(ctx, "p"); err == nil || err.Error() != "no token" {
		t.Fatal(err)
	}
}

func TestOpenIssue(t *testing.T) {
	ctx := context.Background()
	p := newPeer(t, answer(201, `{"qualifiedId":"qits-77"}`))
	pc := NewProjectsClient(p.URL+"/projects", bearer("Bearer sys"), nil, nil)
	id, err := pc.OpenIssue(ctx, "qits", "Runner login expired", "details")
	if err != nil || id != "qits-77" {
		t.Fatalf("%q %v", id, err)
	}
	r := p.requests()[0]
	if r.Method != "POST" || r.Path != "/projects/api/work" || r.Auth != "Bearer sys" ||
		r.Body["archetype"] != "ISSUE" || r.Body["project"] != "qits" || r.Body["title"] != "Runner login expired" || r.Body["description"] != "details" {
		t.Fatalf("%+v", r)
	}
	for name, c := range map[string]*ProjectsClient{
		"nil":       nil,
		"refused":   NewProjectsClient(newPeer(t, answer(403, `denied`)).URL, nil, nil, nil),
		"no id":     NewProjectsClient(newPeer(t, answer(201, `{}`)).URL, nil, nil, nil),
		"garbled":   NewProjectsClient(newPeer(t, answer(201, `nope`)).URL, nil, nil, nil),
		"bearer":    NewProjectsClient("http://x", failingBearer, nil, nil),
		"unreached": NewProjectsClient("http://127.0.0.1:1", nil, nil, nil),
	} {
		if _, err := c.OpenIssue(ctx, "p", "t", "d"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestResolveIssue(t *testing.T) {
	ctx := context.Background()
	for status, ok := range map[int]bool{200: true, 409: true, 404: true, 500: false, 403: false} {
		p := newPeer(t, answer(status, ``))
		err := NewProjectsClient(p.URL+"/projects", nil, nil, nil).ResolveIssue(ctx, "qits-77", "login restored")
		if (err == nil) != ok {
			t.Errorf("status %d: %v", status, err)
		}
		r := p.requests()[0]
		if r.Path != "/projects/api/work/qits-77/status" || r.Body["target"] != "RESOLVED" || r.Body["reason"] != "login restored" {
			t.Fatalf("%+v", r)
		}
	}
	if err := (*ProjectsClient)(nil).ResolveIssue(ctx, "q", "r"); err == nil {
		t.Fatal("nil")
	}
	if err := NewProjectsClient("http://x", failingBearer, nil, nil).ResolveIssue(ctx, "q", "r"); err == nil {
		t.Fatal("bearer")
	}
	if err := NewProjectsClient("http://127.0.0.1:1", nil, nil, nil).ResolveIssue(ctx, "q", "r"); err == nil {
		t.Fatal("unreachable")
	}
}

// --- EgressClient ---

func TestClaudeCredential(t *testing.T) {
	ctx := context.Background()
	p := newPeer(t, answer(200, `{"held":true,"usable":false,"lastRefreshError":"refresh token revoked"}`))
	e := NewEgressClient(p.URL+"/egress", bearer("Bearer sys"), nil, nil)
	st, err := e.ClaudeCredential(ctx)
	if err != nil || !st.Held || st.Usable || st.LastRefreshError == nil || *st.LastRefreshError != "refresh token revoked" {
		t.Fatalf("%+v %v", st, err)
	}
	if r := p.requests()[0]; r.Path != "/egress/api/claude-credential" || r.Auth != "Bearer sys" {
		t.Fatalf("%+v", r)
	}
	// usable defaults to true; a blank error is no error.
	q := newPeer(t, answer(200, `{"held":false,"lastRefreshError":"  "}`))
	st, err = NewEgressClient(q.URL+"/egress/api", failingBearer, nil, nil).ClaudeCredential(ctx)
	if err != nil || st.Held || !st.Usable || st.LastRefreshError != nil {
		t.Fatalf("%+v %v", st, err)
	}
	if q.requests()[0].Auth != "" || q.requests()[0].Path != "/egress/api/claude-credential" {
		t.Fatalf("%+v", q.requests()[0])
	}
	// The login's own end is read in UTC; an absent, null, blank or garbled one is no date.
	for raw, want := range map[string]string{
		`"2026-12-28T05:50:31Z"`:          "2026-12-28T05:50:31Z",
		`"2026-12-28T06:50:31.123+01:00"`: "2026-12-28T05:50:31.123Z",
		`null`:                            "", `""`: "", `"soon"`: "", `17`: "",
	} {
		c := newPeer(t, answer(200, `{"held":true,"usable":true,"refreshExpiresAt":`+raw+`}`))
		st, err := NewEgressClient(c.URL+"/egress", nil, nil, nil).ClaudeCredential(ctx)
		if err != nil || !st.Held || !st.Usable {
			t.Fatalf("%s: %+v %v", raw, st, err)
		}
		got := ""
		if st.RefreshExpiresAt != nil {
			got = st.RefreshExpiresAt.Format(time.RFC3339Nano)
		}
		if got != want {
			t.Errorf("refreshExpiresAt %s read as %q, want %q", raw, got, want)
		}
	}
	// Unconfigured: nothing to say, and no error.
	if st, err := NewEgressClient("", nil, nil, nil).ClaudeCredential(ctx); st != nil || err != nil {
		t.Fatalf("%v %v", st, err)
	}
	if st, err := (*EgressClient)(nil).ClaudeCredential(ctx); st != nil || err != nil {
		t.Fatal("nil")
	}
	if _, err := NewEgressClient(newPeer(t, answer(503, ``)).URL, nil, nil, nil).ClaudeCredential(ctx); err == nil || !strings.Contains(err.Error(), "answered 503") {
		t.Fatal(err)
	}
	if _, err := NewEgressClient(newPeer(t, answer(200, `x`)).URL, nil, nil, nil).ClaudeCredential(ctx); err == nil {
		t.Fatal("garbled")
	}
	if _, err := NewEgressClient("http://127.0.0.1:1", nil, nil, nil).ClaudeCredential(ctx); err == nil {
		t.Fatal("unreachable")
	}
}

// --- OnboardingClient ---

func TestMintTargetToken(t *testing.T) {
	ctx := context.Background()
	p := newPeer(t, answer(201, `{"id":"ot-1","token":"qits_onb_x","pageUrl":"https://h/onboarding/#t=qits_onb_x"}`))
	o := NewOnboardingClient(p.URL+"/onboarding/", bearer("Bearer suite"), nil, nil)
	tok, err := o.MintTargetToken(ctx, "target-1", "build-box")
	if err != nil || tok != (OnboardingToken{ID: "ot-1", Token: "qits_onb_x", PageURL: "https://h/onboarding/#t=qits_onb_x"}) {
		t.Fatalf("%+v %v", tok, err)
	}
	r := p.requests()[0]
	if r.Method != "POST" || r.Path != "/onboarding/api/tokens" || r.Auth != "Bearer suite" ||
		r.Body["kind"] != "TARGET" || r.Body["label"] != "build-box" || r.Body["targetId"] != "target-1" || r.Body["ttl"] != OnboardingTTL {
		t.Fatalf("%+v", r)
	}
	for name, c := range map[string]*OnboardingClient{
		"nil":       nil,
		"no url":    NewOnboardingClient("", nil, nil, nil),
		"refused":   NewOnboardingClient(newPeer(t, answer(503, `{"error":"down"}`)).URL, nil, nil, nil),
		"garbled":   NewOnboardingClient(newPeer(t, answer(201, `nope`)).URL, nil, nil, nil),
		"no token":  NewOnboardingClient(newPeer(t, answer(201, `{"id":"x"}`)).URL, nil, nil, nil),
		"bearer":    NewOnboardingClient("http://x", failingBearer, nil, nil),
		"unreached": NewOnboardingClient("http://127.0.0.1:1", nil, nil, nil),
	} {
		if _, err := c.MintTargetToken(ctx, "t", "l"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRevokeToken(t *testing.T) {
	ctx := context.Background()
	for status, ok := range map[int]bool{200: true, 409: true, 404: true, 500: false, 401: false} {
		p := newPeer(t, answer(status, `{}`))
		err := NewOnboardingClient(p.URL+"/onboarding/api", bearer(""), nil, nil).RevokeToken(ctx, "ot 1")
		if (err == nil) != ok {
			t.Errorf("status %d: %v", status, err)
		}
		if r := p.requests()[0]; r.Method != "DELETE" || r.Path != "/onboarding/api/tokens/ot%201" || r.Auth != "" {
			t.Fatalf("%+v", r)
		}
	}
	if err := (*OnboardingClient)(nil).RevokeToken(ctx, "x"); err == nil {
		t.Fatal("nil")
	}
	if err := NewOnboardingClient("http://x", failingBearer, nil, nil).RevokeToken(ctx, "x"); err == nil {
		t.Fatal("bearer")
	}
	if err := NewOnboardingClient("http://127.0.0.1:1", nil, nil, nil).RevokeToken(ctx, "x"); err == nil {
		t.Fatal("unreachable")
	}
}

func TestConstructorsDefaultTimeouts(t *testing.T) {
	if NewProjectsClient("x", nil, nil, nil).httpClient.Timeout != 5*time.Second ||
		NewEgressClient("x", nil, nil, nil).httpClient.Timeout != 5*time.Second ||
		NewOnboardingClient("x", nil, nil, nil).httpClient.Timeout != 10*time.Second {
		t.Fatal("default timeouts")
	}
	hc := &http.Client{Timeout: time.Second}
	if NewOnboardingClient("x", nil, hc, nil).httpClient != hc || NewCommissioner("x", "a", "b", hc, nil).httpClient != hc {
		t.Fatal("explicit client ignored")
	}
}

// An answer shows the slug when it can, and does not wait long for it.
func TestShownSlugOf(t *testing.T) {
	ctx := context.Background()
	var slow atomic.Bool
	slow.Store(true)
	up := aProject(map[string]string{"p1": "qits"})
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			<-r.Context().Done()
			return
		}
		up(w, r)
	})
	pc := NewProjectsClient(p.URL+"/projects/api", bearer(""), nil, nil)
	began := time.Now()
	for range 3 {
		if got := pc.ShownSlugOf(ctx, "p1"); got != "" || len(p.requests()) != 1 {
			t.Fatalf("slow: %q after %d calls", got, len(p.requests()))
		}
	}
	if took := time.Since(began); took > 2*shownSlugWait {
		t.Fatalf("waited %s", took)
	}
	slow.Store(false)
	pc.failed = time.Time{}
	for range 2 {
		if got := pc.ShownSlugOf(ctx, "p1"); got != "qits" || len(p.requests()) != 2 {
			t.Fatalf("up: %q after %d calls", got, len(p.requests()))
		}
	}
	var none *ProjectsClient
	if none.ShownSlugOf(ctx, "p1") != "" || pc.ShownSlugOf(ctx, "") != "" {
		t.Fatal("nil or empty")
	}
}

// qits-4786: HasImageTag lists an image's tags at qits-artifacts with the service's bearer.
func TestArtifactsHasImageTag(t *testing.T) {
	var path, authz string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authz = r.URL.EscapedPath(), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"tags":[{"tag":"2026.1222.203357","digest":"sha256:a"}]}`)
	}))
	defer srv.Close()
	c := NewArtifactsClient(srv.URL+"/artifacts", func(context.Context) (string, error) { return "Bearer sys", nil }, srv.Client(), nil)
	ctx := context.Background()

	if held, err := c.HasImageTag(ctx, "qits/qits-system-runner-go", "2026.1222.203357"); err != nil || !held {
		t.Fatalf("present tag = %v, %v", held, err)
	}
	if path != "/artifacts/api/repositories/qits/images/qits-system-runner-go/tags" || authz != "Bearer sys" {
		t.Fatalf("asked %s with %q", path, authz)
	}
	if held, err := c.HasImageTag(ctx, "qits/qits-system-runner-go", "2026.1222.191349"); err != nil || held {
		t.Fatalf("absent tag = %v, %v", held, err)
	}
	status = http.StatusBadGateway
	if _, err := c.HasImageTag(ctx, "qits/qits-system-runner-go", "2026.1222.203357"); err == nil {
		t.Fatal("a 502 answered no error")
	}
	if _, err := NewArtifactsClient("http://127.0.0.1:1", nil, nil, nil).HasImageTag(ctx, "qits/x", "1"); err == nil {
		t.Fatal("an unreachable qits-artifacts answered no error")
	}
	if _, err := NewArtifactsClient("", nil, nil, nil).HasImageTag(ctx, "qits/x", "1"); err == nil {
		t.Fatal("no address answered no error")
	}
}
