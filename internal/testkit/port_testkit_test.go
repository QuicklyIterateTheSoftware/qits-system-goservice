package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestMain(m *testing.M) { Main(m) }

// fatalTB records a Fatalf and ends the goroutine, so a helper's own failure path can be
// asserted without failing the test that drives it.
type fatalTB struct {
	testing.TB
	mu    sync.Mutex
	fatal string
}

func (f *fatalTB) Helper() {}

func (f *fatalTB) Fatalf(format string, args ...any) {
	f.mu.Lock()
	f.fatal = fmt.Sprintf(format, args...)
	f.mu.Unlock()
	runtime.Goexit()
}

func (f *fatalTB) Fatal(args ...any) { f.Fatalf("%s", fmt.Sprint(args...)) }

// failsWith runs fn against a fatalTB on its own goroutine and answers the Fatalf message.
func failsWith(t *testing.T, fn func(tb testing.TB)) string {
	t.Helper()
	tb := &fatalTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(tb)
	}()
	<-done
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.fatal
}

func do(t *testing.T, method, url, auth string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			r = strings.NewReader(b)
		default:
			raw, _ := json.Marshal(b)
			r = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

const basic = "Basic ZGV2LXFpdHMtc3lzdGVtOnN1aXRlLXNlY3JldA=="

func TestIdpDiscoveryAndKeysValidateItsTokens(t *testing.T) {
	idp := NewIdp(t)
	code, raw := do(t, http.MethodGet, idp.URL+"/.well-known/openid-configuration", "", nil)
	var disc map[string]string
	if code != 200 || json.Unmarshal(raw, &disc) != nil || disc["issuer"] != idp.URL || disc["jwks_uri"] != idp.URL+"/jwks" {
		t.Fatalf("discovery = %d %s", code, raw)
	}
	code, raw = do(t, http.MethodGet, idp.URL+"/jwks", "", nil)
	if code != 200 || !strings.Contains(string(raw), `"kid":"k1"`) {
		t.Fatalf("jwks = %d %s", code, raw)
	}

	v := idp.Validator()
	claims, err := v.Validate(context.Background(), idp.Mint(t, "qits:operator"))
	if err != nil {
		t.Fatalf("Validate(Mint): %v", err)
	}
	if claims.Subject != "an-operator" {
		t.Errorf("Mint subject = %q", claims.Subject)
	}
	claims, err = v.Validate(context.Background(), idp.MintSub(t, "someone", "qits:system"))
	if err != nil || claims.Subject != "someone" {
		t.Fatalf("Validate(MintSub) = %+v, %v", claims, err)
	}
	if _, err := v.Validate(context.Background(), "not-a-jwt"); err == nil {
		t.Error("garbage validated")
	}
}

func TestIdpIntrospectsOnlyGrantedBearers(t *testing.T) {
	idp := NewIdp(t)
	url := idp.URL + "/api/tokens/introspect"
	if code, _ := do(t, http.MethodPost, url, "", "{bad"); code != http.StatusBadRequest {
		t.Errorf("bad json = %d, want 400", code)
	}
	if code, _ := do(t, http.MethodPost, url, "", map[string]string{"token": "qits_tok_unknown"}); code != http.StatusNotFound {
		t.Errorf("unknown token = %d, want 404", code)
	}
	idp.GrantBearer("Bearer qits_tok_granted", "a-client", "qits:operator", "qits:system")
	code, raw := do(t, http.MethodPost, url, "", map[string]string{"token": "qits_tok_granted"})
	var ans struct {
		AccessToken string `json:"accessToken"`
		ExpiresIn   int    `json:"expiresIn"`
	}
	if code != 200 || json.Unmarshal(raw, &ans) != nil || ans.ExpiresIn != 3600 {
		t.Fatalf("granted = %d %s", code, raw)
	}
	claims, err := idp.Validator().Validate(context.Background(), ans.AccessToken)
	if err != nil || claims.Subject != "a-client" {
		t.Fatalf("exchanged token = %+v, %v", claims, err)
	}
	idp.Reset()
	if code, _ := do(t, http.MethodPost, url, "", map[string]string{"token": "qits_tok_granted"}); code != http.StatusNotFound {
		t.Errorf("after Reset = %d, want 404", code)
	}
}

// The commissioning endpoints behave as the Java IdpStub: Basic client auth, POST mints with a
// counted id and a secret, GET lists the live ones, DELETE removes one once.
func TestIdpCommissioningEndpoints(t *testing.T) {
	for _, c := range []struct {
		path, idKey, secretKey, wantID, wantSecret string
	}{
		{"/api/tokens", "tokenId", "token", "tok-1", "qits_tok_suite-1"},
		{"/api/clients", "clientId", "secret", "target-runner-client-1", "target-runner-s3cr3t-1"},
	} {
		t.Run(c.path, func(t *testing.T) {
			idp := NewIdp(t)
			base := idp.URL + c.path
			for _, probe := range []struct{ method, url string }{
				{http.MethodPost, base}, {http.MethodGet, base}, {http.MethodDelete, base + "/x"},
			} {
				code, raw := do(t, probe.method, probe.url, "", nil)
				if code != http.StatusUnauthorized || !strings.Contains(string(raw), "no client") {
					t.Errorf("%s %s without Basic = %d %s", probe.method, probe.url, code, raw)
				}
			}
			code, raw := do(t, http.MethodPost, base, basic, map[string]string{"contextKind": "TARGET", "contextId": "t-1"})
			var created map[string]any
			if code != http.StatusCreated || json.Unmarshal(raw, &created) != nil {
				t.Fatalf("POST = %d %s", code, raw)
			}
			if created[c.idKey] != c.wantID || created[c.secretKey] != c.wantSecret || created["contextId"] != "t-1" {
				t.Errorf("POST answered %v", created)
			}
			code, raw = do(t, http.MethodGet, base, basic, nil)
			var list []map[string]any
			if code != 200 || json.Unmarshal(raw, &list) != nil || len(list) != 1 || list[0][c.idKey] != c.wantID {
				t.Fatalf("GET = %d %s", code, raw)
			}
			if _, leaked := list[0][c.secretKey]; leaked {
				t.Errorf("the listing carries the secret: %v", list[0])
			}
			if code, _ := do(t, http.MethodPut, base, basic, nil); code != http.StatusMethodNotAllowed {
				t.Errorf("PUT = %d, want 405", code)
			}
			if code, _ := do(t, http.MethodGet, base+"/"+c.wantID, basic, nil); code != http.StatusMethodNotAllowed {
				t.Errorf("GET by id = %d, want 405", code)
			}
			if code, _ := do(t, http.MethodDelete, base+"/"+c.wantID, basic, nil); code != http.StatusNoContent {
				t.Errorf("DELETE = %d, want 204", code)
			}
			if code, _ := do(t, http.MethodDelete, base+"/"+c.wantID, basic, nil); code != http.StatusNotFound {
				t.Errorf("second DELETE = %d, want 404", code)
			}
			idp.mu.Lock()
			reqs := append([]string(nil), idp.Requests...)
			idp.mu.Unlock()
			if len(reqs) == 0 || reqs[0] != "POST /idp"+c.path {
				t.Errorf("Requests = %v", reqs)
			}
			// Reset counts from 1 again.
			idp.Reset()
			_, raw = do(t, http.MethodPost, base, basic, map[string]string{})
			if !strings.Contains(string(raw), `"`+c.wantID+`"`) {
				t.Errorf("after Reset POST = %s, want %s again", raw, c.wantID)
			}
		})
	}
}

func TestFakeDockerMarkers(t *testing.T) {
	fd := NewFakeDocker(t)
	if fi, err := os.Stat(fd.BinaryPath); err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("fake docker binary not executable: %v", err)
	}
	run := func() string {
		out, err := exec.Command(fd.BinaryPath, "node", "ls").Output()
		if err != nil {
			t.Fatalf("fake docker node ls: %v", err)
		}
		return string(out)
	}
	if !strings.Contains(run(), "fake-host") {
		t.Fatal("node ls without marker lists no node")
	}
	if err := fd.SetMarker("no-nodes", true); err != nil {
		t.Fatal(err)
	}
	if out := run(); out != "" {
		t.Errorf("node ls with no-nodes = %q, want nothing", out)
	}
	if err := fd.SetMarker("no-nodes", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run(), "fake-host") {
		t.Error("clearing the marker did not bring the node back")
	}
	if err := fd.SetMarker("no-such-marker", false); err != nil {
		t.Errorf("clearing an absent marker: %v", err)
	}
	// A marker path that cannot be removed is reported.
	blocker := filepath.Join(fd.Dir, "blocked")
	if err := os.MkdirAll(filepath.Join(blocker, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fd.SetMarker("blocked", false); err == nil {
		t.Error("removing a non-empty directory as a marker reported no error")
	}

	for _, m := range fakeDockerMarkers {
		if err := fd.SetMarker(m, true); err != nil {
			t.Fatal(err)
		}
	}
	fd.ResetMarkers()
	for _, m := range append(fakeDockerMarkers, "calls.log") {
		if _, err := os.Stat(filepath.Join(fd.Dir, m)); !os.IsNotExist(err) {
			t.Errorf("%s survived ResetMarkers", m)
		}
	}
}

func onbMint(t *testing.T, o *Onboarding, auth string, body any) (int, map[string]any) {
	t.Helper()
	code, raw := do(t, http.MethodPost, o.URL+"/onboarding/api/tokens", auth, body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return code, m
}

func TestOnboardingFake(t *testing.T) {
	o := NewOnboarding(t)
	const bearer = "Bearer x"
	target := map[string]any{"kind": "TARGET", "targetId": "t-1", "label": "lab"}

	if code, m := onbMint(t, o, "", target); code != 401 || m["error"] != "unauthorized" {
		t.Errorf("no bearer = %d %v", code, m)
	}
	if code, m := onbMint(t, o, bearer, map[string]any{"kind": "USER"}); code != 400 || m["error"] != "bad-request" {
		t.Errorf("not TARGET = %d %v", code, m)
	}
	if code, _ := onbMint(t, o, bearer, "{nope"); code != 400 {
		t.Errorf("bad json = %d", code)
	}
	code, m := onbMint(t, o, bearer, target)
	if code != 201 || m["state"] != "ACTIVE" || m["id"] != "00000000-0000-4000-9000-000000000001" {
		t.Fatalf("mint = %d %v", code, m)
	}
	id := m["id"].(string)
	tok, ok := o.Token(id)
	if !ok || !tok.Active || tok.TargetID != "t-1" || tok.Label != "lab" || tok.Token != m["token"] {
		t.Errorf("Token(%s) = %+v, %v", id, tok, ok)
	}
	if !strings.HasPrefix(tok.Token, "qits_onb_t_qk1.") || !strings.Contains(tok.Token, "~suite-") || !strings.Contains(m["line"].(string), tok.Token) {
		t.Errorf("token %q / line %v", tok.Token, m["line"])
	}
	if _, ok := o.Token("missing"); ok {
		t.Error("Token(missing) found one")
	}

	// CheckTarget refuses an unknown target, but the body is still recorded.
	o.CheckTarget = func(id string) bool { return id == "t-1" }
	if code, m := onbMint(t, o, bearer, map[string]any{"kind": "TARGET", "targetId": "t-2"}); code != 400 || !strings.Contains(fmt.Sprint(m["detail"]), "t-2") {
		t.Errorf("unknown target = %d %v", code, m)
	}
	if got := len(o.Mints()); got != 2 {
		t.Errorf("Mints = %d, want 2", got)
	}

	revoke := func(id string) (int, map[string]any) {
		code, raw := do(t, http.MethodDelete, o.URL+"/onboarding/api/tokens/"+id, bearer, nil)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return code, m
	}
	if code, m := revoke("nope"); code != 404 || m["error"] != "not-found" {
		t.Errorf("revoke unknown = %d %v", code, m)
	}
	if code, m := revoke(id); code != 200 || m["state"] != "REVOKED" {
		t.Errorf("revoke = %d %v", code, m)
	}
	if code, m := revoke(id); code != 409 || m["error"] != "not-active" {
		t.Errorf("revoke twice = %d %v", code, m)
	}
	if got := o.Revoked(); len(got) != 1 || got[0] != id {
		t.Errorf("Revoked = %v", got)
	}

	// A spent token cannot be revoked either.
	_, m2 := onbMint(t, o, bearer, target)
	id2 := m2["id"].(string)
	o.Spend(id2)
	o.Spend("unknown") // no effect
	if code, _ := revoke(id2); code != 409 {
		t.Errorf("revoke spent = %d, want 409", code)
	}

	o.SetDown(true)
	if code, m := onbMint(t, o, bearer, target); code != 503 || m["error"] != "down" {
		t.Errorf("mint while down = %d %v", code, m)
	}
	if code, _ := revoke(id2); code != 503 {
		t.Errorf("revoke while down = %d", code)
	}
	o.SetDown(false)

	o.Reset()
	if len(o.Mints()) != 0 || len(o.Revoked()) != 0 || o.CheckTarget != nil {
		t.Error("Reset kept state")
	}
	if _, ok := o.Token(id); ok {
		t.Error("Reset kept a token")
	}
	if _, m := onbMint(t, o, bearer, target); m["id"] != "00000000-0000-4000-9000-000000000001" {
		t.Errorf("after Reset id = %v, want counting from 1", m["id"])
	}
}

func registeredTarget(t *testing.T, env *Env, targetID, clientID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := env.Q.CreateTarget(ctx, store.CreateTargetParams{ID: targetID, Name: "lab", SlotsTotal: 4, CreatedAt: now}); err != nil {
		t.Fatalf("create target: %v", err)
	}
	if _, err := env.Q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{ID: targetID, ClientID: &clientID, RegisteredAt: &now}); err != nil {
		t.Fatalf("register target: %v", err)
	}
}

func TestStartServesAndResetCleans(t *testing.T) {
	env := Start(t)
	if env.URL == "" || env.Pool == nil || env.Targets == nil || env.Onboarding == nil {
		t.Fatalf("Start left parts unwired: %+v", env)
	}
	if code, _ := do(t, http.MethodGet, env.URL+"/system/q/health/ready", "", nil); code != 200 {
		t.Errorf("readiness = %d, want 200 without a credential", code)
	}
	if code, _ := do(t, http.MethodGet, env.URL+"/system/api/targets", "", nil); code != 401 {
		t.Errorf("targets without credential = %d, want 401", code)
	}
	if code, _ := do(t, http.MethodGet, env.URL+"/system/api/targets", "Bearer "+env.Idp.Mint(t, "qits:admin"), nil); code != 200 {
		t.Errorf("targets with a JWT = %d, want 200", code)
	}
	env.Idp.GrantBearer("qits_tok_operator", "an-operator", "qits:admin")
	if code, raw := do(t, http.MethodGet, env.URL+"/system/api/targets", "Bearer qits_tok_operator", nil); code != 200 {
		t.Errorf("targets with an opaque bearer = %d %s, want 200", code, raw)
	}
	// The overview reads through the fake docker CLI.
	if code, raw := do(t, http.MethodGet, env.URL+"/system/api/overview", "Bearer "+env.Idp.Mint(t, "qits:admin"), nil); code != 200 {
		t.Errorf("overview = %d %s", code, raw)
	}
	calls, _ := os.ReadFile(filepath.Join(env.FakeDocker.Dir, "calls.log"))
	if len(calls) == 0 {
		t.Error("the overview did not reach the fake docker")
	}

	registeredTarget(t, env, "00000000-0000-4000-8000-0000000000a1", "client-a1")
	_ = env.FakeDocker.SetMarker("no-nodes", true)
	env.Onboarding.SetDown(true)
	env.Reset(t)
	var n int
	if err := env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM target`).Scan(&n); err != nil || n != 0 {
		t.Errorf("targets after Reset = %d (%v)", n, err)
	}
	if _, err := os.Stat(filepath.Join(env.FakeDocker.Dir, "no-nodes")); !os.IsNotExist(err) {
		t.Error("Reset kept a fake docker marker")
	}
	if code, _ := onbMint(t, env.Onboarding, "Bearer x", map[string]any{"kind": "TARGET", "targetId": "x"}); code != 201 {
		t.Errorf("onboarding after Reset = %d, want serving again", code)
	}
	if code, _ := do(t, http.MethodGet, env.URL+"/system/api/targets", "Bearer qits_tok_operator", nil); code != 401 {
		t.Errorf("an opaque bearer survived Reset: %d", code)
	}

	// Reset on a database that is gone fails the test rather than leaving rows behind.
	env.Pool.Close()
	if msg := failsWith(t, func(tb testing.TB) { env.Reset(tb) }); !strings.Contains(msg, "reset tables") {
		t.Errorf("Reset on a closed pool = %q", msg)
	}
}

func TestFakeRunnerRoundTrip(t *testing.T) {
	env := Start(t)
	env.Reset(t)
	ctx := context.Background()
	const targetID, clientID = "00000000-0000-4000-8000-0000000000b1", "client-b1"
	registeredTarget(t, env, targetID, clientID)

	fr := env.DialRunner(t, "Bearer "+env.Idp.MintSub(t, clientID, "qits:target-runner"))
	if err := fr.Hello(3, "vol-b1"); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	ack := fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	if ack.Raw["slots"] != float64(3) {
		t.Errorf("ack slots = %v, want 3", ack.Raw["slots"])
	}
	_ = fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })
	if !env.Registry.Connected(targetID) {
		t.Fatal("target not connected after hello")
	}

	// Without a responder a docker frame lands in the inbox, and the reply completes the call.
	done := make(chan error, 1)
	go func() {
		res, err := env.DockerRPC.Call(ctx, targetID, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
		if err == nil && res.Status != "OK" {
			err = fmt.Errorf("status %s", res.Status)
		}
		done <- err
	}()
	req := fr.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeDocker })
	if err := fr.Send(map[string]any{"type": protocol.TypeDockerResult, "requestId": req.Raw["requestId"], "status": "OK", "body": "[]"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("docker call answered from the inbox: %v", err)
	}

	// With responders installed, docker and exec frames are answered automatically.
	fr.OnDocker(func(req map[string]any) map[string]any {
		return map[string]any{"type": protocol.TypeDockerResult, "requestId": req["requestId"], "status": "OK", "body": `[{"Names":"auto"}]`}
	})
	res, err := env.DockerRPC.Call(ctx, targetID, "LIST_CONTAINERS", nil, nil, nil, nil, nil)
	if err != nil || res.Body == nil || !strings.Contains(*res.Body, "auto") {
		t.Fatalf("auto docker = %+v, %v", res, err)
	}
	fr.OnExec(func(req map[string]any) map[string]any {
		return map[string]any{"type": protocol.TypeExecResult, "requestId": req["requestId"], "status": "OK", "text": "hi", "offset": 2}
	})
	execID := "e1"
	eres, err := env.ExecRPC.Call(ctx, targetID, "LOG_PAGE", "lease-1", &execID, nil, nil, nil, nil, nil, nil, nil, false, 3*time.Second)
	if err != nil || eres.Text == nil || *eres.Text != "hi" {
		t.Fatalf("auto exec = %+v, %v", eres, err)
	}

	// A frame that does not decode is dropped, not delivered.
	if err := fr.Send(map[string]any{"type": protocol.TypeHeartbeat}); err != nil {
		t.Fatal(err)
	}

	// AwaitFrame gives up after its timeout.
	if msg := failsWith(t, func(tb testing.TB) {
		fr.AwaitFrame(tb, 50*time.Millisecond, func(protocol.Envelope) bool { return false })
	}); !strings.Contains(msg, "timed out") {
		t.Errorf("AwaitFrame timeout message = %q", msg)
	}

	// A custom version hello on a second connection, then Close ends it: AwaitFrame on a
	// closed runner says so.
	fr.Close()
	fr2 := env.DialRunner(t, "Bearer "+env.Idp.MintSub(t, clientID, "qits:target-runner"))
	if err := fr2.HelloVersion("0.0.1-old", 2, "", false); err != nil {
		t.Fatalf("HelloVersion: %v", err)
	}
	_ = fr2.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck || e.Type == protocol.TypeUpgrade })
	fr2.Close()
	if msg := failsWith(t, func(tb testing.TB) {
		fr2.AwaitFrame(tb, 5*time.Second, func(protocol.Envelope) bool { return false })
	}); !strings.Contains(msg, "closed") {
		t.Errorf("AwaitFrame on a closed runner = %q", msg)
	}
	if err := fr2.Send(map[string]any{"type": protocol.TypeHeartbeat}); err == nil {
		t.Error("Send on a closed runner succeeded")
	}
	if err := fr2.Send(map[string]any{"type": make(chan int)}); err == nil {
		t.Error("Send of an unencodable frame succeeded")
	}
}

func TestDialRunnerFailsAgainstNothing(t *testing.T) {
	env := &Env{URL: "http://127.0.0.1:1"}
	if msg := failsWith(t, func(tb testing.TB) { env.DialRunner(tb, "") }); !strings.Contains(msg, "dial runner socket") {
		t.Errorf("DialRunner failure = %q", msg)
	}
}
