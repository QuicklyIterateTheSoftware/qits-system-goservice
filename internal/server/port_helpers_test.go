package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// portEnv is a wired service (testkit.Start) with plain-HTTP helpers for the ported door suites.
type portEnv struct {
	t   *testing.T
	env *testkit.Env
}

func portStart(t *testing.T) *portEnv {
	t.Helper()
	return &portEnv{t: t, env: testkit.Start(t)}
}

// as is a signed bearer for sub holding exactly roles.
func (p *portEnv) as(sub string, roles ...string) string {
	return "Bearer " + p.env.Idp.MintSub(p.t, sub, roles...)
}

func (p *portEnv) admin() string { return p.as("an-operator", "qits:admin") }

// raw answers status, headers and the body text of one request; extra is header pairs.
func (p *portEnv) raw(bearer, method, path, body string, extra ...string) (int, http.Header, string) {
	p.t.Helper()
	return portDo(p.t, p.env.URL, bearer, method, path, body, extra...)
}

// json answers status and the decoded JSON body (nil when empty or not JSON).
func (p *portEnv) json(bearer, method, path, body string, extra ...string) (int, any) {
	p.t.Helper()
	status, _, text := p.raw(bearer, method, path, body, extra...)
	return status, portDecode(text)
}

// want fails unless method path answers status for bearer; it answers the decoded body.
func (p *portEnv) want(status int, bearer, method, path, body string) any {
	p.t.Helper()
	got, _, text := p.raw(bearer, method, path, body)
	if got != status {
		p.t.Fatalf("%s %s = %d, want %d; body = %s", method, path, got, status, text)
	}
	return portDecode(text)
}

func (p *portEnv) sql(query string, args ...any) {
	p.t.Helper()
	if _, err := p.env.Pool.Exec(context.Background(), query, args...); err != nil {
		p.t.Fatalf("exec %q: %v", query, err)
	}
}

// dockerCalls are the argv lines the fake docker CLI was run with, oldest first.
func (p *portEnv) dockerCalls() []string {
	raw, _ := os.ReadFile(filepath.Join(p.env.FakeDocker.Dir, "calls.log"))
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func (p *portEnv) countCalls(fragment string) int {
	n := 0
	for _, c := range p.dockerCalls() {
		if strings.Contains(c, fragment) {
			n++
		}
	}
	return n
}

func (p *portEnv) clearCalls() {
	_ = os.Remove(filepath.Join(p.env.FakeDocker.Dir, "calls.log"))
}

// markerT writes a fake-docker marker file for the duration of t.
func (p *portEnv) markerT(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(p.env.FakeDocker.Dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("marker %s: %v", name, err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

func portDo(t *testing.T, base, bearer, method, path, body string, extra ...string) (int, http.Header, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, base+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(raw)
}

func portDecode(text string) any {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil
	}
	return v
}

// pat reads a dotted path of a decoded JSON value; a numeric segment indexes an array.
func pat(v any, path string) any {
	cur := v
	if path == "" {
		return cur
	}
	for _, key := range strings.Split(path, ".") {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(c) {
				return nil
			}
			cur = c[i]
		default:
			return nil
		}
	}
	return cur
}

// pstr is pat as a string ("" when absent or not a string).
func pstr(v any, path string) string {
	s, _ := pat(v, path).(string)
	return s
}

// plen is the length of the array at path (-1 when it is not one).
func plen(v any, path string) int {
	a, ok := pat(v, path).([]any)
	if !ok {
		return -1
	}
	return len(a)
}

// checks asserts every path of v equals its want, compared as JSON numbers / strings.
func checks(t *testing.T, v any, want map[string]any) {
	t.Helper()
	for path, w := range want {
		got := pat(v, path)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(w)
		if string(gb) != string(wb) {
			t.Errorf("%s = %s, want %s", path, gb, wb)
		}
	}
}

// eventually polls cond until it holds or 5 s pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
