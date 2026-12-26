package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

// fakeWorkspaces answers every call with one answer and keeps what it was asked.
type fakeWorkspaces struct {
	*httptest.Server
	mu       sync.Mutex
	status   int
	body     string
	location string
	asked    []string // method, path, Authorization and body
}

func (f *fakeWorkspaces) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.asked = append(f.asked, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body)}, " "))
	w.Header().Set("Content-Type", "application/json")
	if f.location != "" {
		w.Header().Set("Location", f.location)
	}
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.body)
}

// answers sets the next answer and forgets what was asked.
func (f *fakeWorkspaces) answers(status int, body, location string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body, f.location, f.asked = status, body, location, nil
}

func (f *fakeWorkspaces) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// syncBuffer is a log that many goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A person's claim or report of a lease that is not here is qits-workspaces' to answer (qits-5350).
func TestAdhocForward(t *testing.T) {
	log := &syncBuffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	there := &fakeWorkspaces{}
	there.Server = httptest.NewServer(there)
	t.Cleanup(there.Close)
	s := connectedLab(t, func(c *config.Config) { c.Targets.WorkspacesURL = there.URL + "/workspaces" })
	holder := "Bearer " + s.env.Idp.MintPerson(t, "bob-id", "qits:admin")
	const (
		id     = "00000000-0000-4000-8000-000000000023"
		leases = "/system/api/leases/"
		claim  = `{"claimant":"secret-cli","host":"laptop"}`
		report = `{"claimant":"secret-cli","state":"EXITED","detail":"done","exitCode":3}`
		lease  = `{"id":"` + id + `","workspaceRowId":17,"state":"EXITED","detail":"done","exitCode":3,"holder":"bob-id","host":"laptop",
			"requestedAt":"2026-01-01T00:00:00Z","grantedAt":"2026-01-01T00:00:01Z","startedAt":"2026-01-01T00:00:02Z","endedAt":null}`
		claimed = `{"lease":` + lease + `,"spec":{"image":"registry.test/qits/workspace:1","env":{"QITS_TOKEN":"secret-env"},"user":"1000:1000","limits":{"memory":"6g","pidsLimit":4096}}}`
	)

	// A lease that is here: its answer is the shape the forwarded one must have.
	st, v, _ := s.call(mtWorkspaceBearer, "POST", "/system/api/leases", `{"slotType":"ADHOC","ownerRef":"17","workKey":"ws-17","holder":"bob-id",
		"spec":{"image":"`+mtWorkspaceImage+`","env":{"QITS_TOKEN":"x"}}}`)
	if st != http.StatusCreated {
		t.Fatalf("create = %d %v", st, v)
	}
	here := leases + v["id"].(string)
	there.answers(500, "", "")
	st, v, _ = s.call(holder, "POST", here+"/claim", claim)
	if st != 200 {
		t.Fatalf("claim here = %d %v", st, v)
	}
	shape := slices.Sorted(maps.Keys(v["lease"].(map[string]any)))
	for _, c := range []struct {
		bearer, path, body string
		status             int
	}{
		{holder, here + "/report", report, 200},
		{holder, here + "/claim", `{"claimant":"other","host":"laptop"}`, 409},
		{"Bearer " + s.env.Idp.MintPerson(t, "alice", "qits:admin"), here + "/claim", claim, 403},
		{holder, leases + "no-id/claim", claim, 404},
		{holder, leases + "no-id/report", report, 404},
		{holder, leases + id + "/claim", `{"claimant":""}`, 400},
		// Not a person.
		{s.alice, leases + id + "/claim", claim, 404},
		{mtWorkspaceBearer, leases + id + "/claim", claim, 403},
		{"Bearer " + s.env.Idp.MintWith(t, "bob-id", map[string]any{"credential_type": "cli", "context_kind": "desk"}, "qits:desk"), leases + id + "/report", report, 404},
		{"Bearer " + s.env.Idp.MintWith(t, "bob-id", map[string]any{"credential_type": "cli", "act": map[string]string{"sub": "x"}}, "qits:admin"), leases + id + "/claim", claim, 404},
	} {
		if st, v, _ := s.call(c.bearer, "POST", c.path, c.body); st != c.status {
			t.Errorf("%s %s = %d %v, not %d", c.path, c.body, st, v, c.status)
		}
	}
	if got := there.requests(); len(got) != 0 {
		t.Errorf("%d requests went to qits-workspaces", len(got))
	}

	// What it grants, in this service's shape.
	there.answers(200, claimed, "")
	req, _ := http.NewRequest("POST", s.env.URL+leases+id+"/claim", strings.NewReader(claim))
	req.Header.Set("Authorization", holder)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Lease map[string]any
		Spec  json.RawMessage
	}
	err = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("claim = %d %q %v", resp.StatusCode, resp.Header.Get("Cache-Control"), err)
	}
	if want := `{"image":"registry.test/qits/workspace:1","env":{"QITS_TOKEN":"secret-env"},"user":"1000:1000","limits":{"memory":"6g","pidsLimit":4096}}`; string(got.Spec) != want {
		t.Errorf("spec = %s", got.Spec)
	}
	if keys := slices.Sorted(maps.Keys(got.Lease)); !slices.Equal(keys, shape) {
		t.Errorf("the lease has %v, not %v", keys, shape)
	}
	checkLease := func(l map[string]any) {
		t.Helper()
		for k, want := range map[string]any{"id": id, "slotType": "ADHOC", "state": "EXITED", "detail": "done", "exitCode": 3.0, "holder": "bob-id",
			"host": "laptop", "ownerApp": "qits-workspaces-goservice", "ownerRef": "17", "spec": nil, "endedAt": nil,
			"requestedAt": "2026-01-01T00:00:00Z", "grantedAt": "2026-01-01T00:00:01Z", "startedAt": "2026-01-01T00:00:02Z"} {
			if l[k] != want {
				t.Errorf("%s = %v, not %v", k, l[k], want)
			}
		}
	}
	checkLease(got.Lease)
	if want := []string{"POST /workspaces/api/adhoc/leases/" + id + "/claim " + holder + " " + claim}; !slices.Equal(there.requests(), want) {
		t.Errorf("the claim was not sent as the caller's own call")
	}
	there.answers(200, lease, "")
	st, v, _ = s.call(holder, "POST", leases+id+"/report", report)
	if st != 200 {
		t.Fatalf("report = %d %v", st, v)
	}
	checkLease(v)
	if want := []string{"POST /workspaces/api/adhoc/leases/" + id + "/report " + holder + " " + report}; !slices.Equal(there.requests(), want) {
		t.Errorf("the report was not sent as the caller's own call")
	}

	// Everything else it may answer.
	elsewhere := &fakeWorkspaces{status: 200, body: claimed}
	elsewhere.Server = httptest.NewServer(elsewhere)
	t.Cleanup(elsewhere.Close)
	const unavailable = "WORKSPACES_UNAVAILABLE"
	for name, c := range map[string]struct {
		status         int
		body, location string
		want           int
		code, message  string
	}{
		"not yours":              {403, `{"code":"NOT_YOUR_LEASE","message":"m"}`, "", 403, "NOT_YOUR_LEASE", "m"},
		"claimed":                {409, `{"code":"LEASE_CLAIMED","message":"m"}`, "", 409, "LEASE_CLAIMED", "m"},
		"ended":                  {410, `{"code":"LEASE_ENDED","message":"m"}`, "", 410, "LEASE_ENDED", "m"},
		"a bad request":          {400, `{"message":"m"}`, "", 400, "", "m"},
		"no such lease":          {404, `{"code":"NO_SUCH_LEASE","message":"m"}`, "", 404, "NO_SUCH_LEASE", "No lease " + id},
		"an older version":       {404, "404 page not found\n", "", 503, unavailable, ""},
		"a 404 of no code":       {404, `{"message":"m"}`, "", 503, unavailable, ""},
		"no such method":         {405, `{"message":"m"}`, "", 503, unavailable, ""},
		"no sign-in":             {401, `{"message":"m"}`, "", 503, unavailable, ""},
		"a role refusal":         {403, `{"message":"m"}`, "", 503, unavailable, ""},
		"an unreadable refusal":  {410, "gone", "", 503, unavailable, ""},
		"an unexpected refusal":  {429, `{"code":"X","message":"m"}`, "", 503, unavailable, ""},
		"a failure":              {500, `{"code":"NO_SUCH_LEASE","message":"m"}`, "", 503, unavailable, ""},
		"unavailable":            {503, `{"code":"LEASE_ENDED","message":"m"}`, "", 503, unavailable, ""},
		"an unreadable 200":      {200, "secret-page", "", 503, unavailable, ""},
		"an empty 200":           {200, `{}`, "", 503, unavailable, ""},
		"a redirect":             {307, "", elsewhere.URL, 503, unavailable, ""},
		"a redirect that is GET": {302, "", elsewhere.URL, 503, unavailable, ""},
	} {
		for path, body := range map[string]string{"/claim": claim, "/report": report} {
			there.answers(c.status, c.body, c.location)
			st, v, _ := s.call(holder, "POST", leases+id+path, body)
			code, _ := v["code"].(string)
			if st != c.want || code != c.code || c.message != "" && v["message"] != c.message {
				t.Errorf("%s, %s = %d %v", name, path, st, v)
			}
			if n := len(there.requests()); n != 1 {
				t.Errorf("%s, %s: %d requests", name, path, n)
			}
		}
	}
	if len(elsewhere.requests()) != 0 {
		t.Error("a redirect was followed")
	}

	said := log.String()
	if !strings.Contains(said, `level=INFO msg="a claim of an ADHOC lease is forwarded to qits-workspaces" leaseId=`+id) {
		t.Error("no forwarded claim is logged")
	}
	if strings.Contains(said, "secret") || strings.Contains(said, strings.TrimPrefix(holder, "Bearer ")) {
		t.Error("the log has a secret")
	}
}
