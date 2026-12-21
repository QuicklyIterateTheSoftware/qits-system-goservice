package dockercli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

func asSys(t *testing.T, err error) *syserr.Error {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) {
		t.Fatalf("want *syserr.Error, got %T %v", err, err)
	}
	return se
}

// script writes an executable shell script and returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidators(t *testing.T) {
	for _, ok := range []string{"dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m", "b248472f7a8e", "a_b-c.d"} {
		if err := RequireContainerRef(ok); err != nil {
			t.Errorf("RequireContainerRef(%q) = %v", ok, err)
		}
		if err := RequireSwarmRef("node", ok); err != nil {
			t.Errorf("RequireSwarmRef(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-rm", "--format=x", "a b", "a;rm", ".hidden", strings.Repeat("a", 129)} {
		if se := asSys(t, RequireContainerRef(bad)); se.Status != 400 || !strings.Contains(se.Message, "invalid container reference") {
			t.Errorf("RequireContainerRef(%q) = %+v", bad, se)
		}
		if se := asSys(t, RequireSwarmRef("service", bad)); se.Status != 400 || !strings.Contains(se.Message, "invalid service reference") {
			t.Errorf("RequireSwarmRef(%q) = %+v", bad, se)
		}
	}

	id := "b248472f7a8e00bba8cd036232373baed8856d90eb77b06c53f3eb0b321fdb17"
	if got, err := RequireFullID(id); err != nil || got != id {
		t.Fatalf("RequireFullID(full) = %q %v", got, err)
	}
	for _, bad := range []string{"abc", "B248472F7A8E", "dev-qits-ci", strings.Repeat("a", 65)} {
		if _, err := RequireFullID(bad); asSys(t, err).Status != 400 {
			t.Errorf("RequireFullID(%q) accepted", bad)
		}
	}
}

func TestRequireTail(t *testing.T) {
	cases := []struct {
		tail, max, want int
		bad             bool
	}{
		{100, 5000, 100, false},
		{9000, 5000, 5000, false},
		{9000, 0, 9000, false},
		{0, 5000, 0, true},
		{-1, 5000, 0, true},
	}
	for _, c := range cases {
		got, err := RequireTail(c.tail, c.max)
		if c.bad {
			if err == nil || asSys(t, err).Status != 400 {
				t.Errorf("RequireTail(%d,%d) want 400, got %d %v", c.tail, c.max, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("RequireTail(%d,%d) = %d %v, want %d", c.tail, c.max, got, err, c.want)
		}
	}
}

func TestNewDefaults(t *testing.T) {
	c := New("  ", 0, nil)
	if c.Binary() != "docker" || c.Timeout() != 10*time.Second || c.log == nil {
		t.Fatalf("defaults: %q %v", c.Binary(), c.Timeout())
	}
	c = New("/usr/bin/docker", time.Second, nil)
	if c.Binary() != "/usr/bin/docker" || c.Timeout() != time.Second {
		t.Fatalf("explicit: %q %v", c.Binary(), c.Timeout())
	}
}

func TestRegistryHost(t *testing.T) {
	cases := map[string]string{
		"registry.dev.localhost:8080/qits/glances":        "registry.dev.localhost:8080",
		"mirror.dev.localhost:8080/hub/nicolargo/glances": "mirror.dev.localhost:8080",
		"localhost:5000/glances":                          "localhost:5000",
		"localhost/glances":                               "localhost",
		"https://registry.example.com/qits/x":             "registry.example.com",
		"nicolargo/glances":                               "",
		"glances":                                         "",
		"   ":                                             "",
	}
	for in, want := range cases {
		if got := registryHost(in); got != want {
			t.Errorf("registryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// DockerClientConfigTest.nothingIsWrittenUnlessBothHalvesAreSet.
func TestWriteCredentialsNeedsBothHalvesAndARegistry(t *testing.T) {
	for _, pair := range [][2]string{{"", ""}, {"dev-qits-system", ""}, {"", "s3cr3t"}, {" ", "s3cr3t"}, {"id", "  "}} {
		c := New("docker", time.Second, nil)
		if err := c.WriteCredentials("registry.dev.localhost:8080/qits/glances", pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
		if c.DockerConfig() != "" {
			t.Fatalf("pair %q wrote a config", pair)
		}
	}
	// Docker Hub names no host, so there is nothing to authenticate to.
	c := New("docker", time.Second, nil)
	if err := c.WriteCredentials("nicolargo/glances", "id", "secret"); err != nil || c.DockerConfig() != "" {
		t.Fatalf("hub repo wrote a config: %q %v", c.DockerConfig(), err)
	}
}

// DockerClientConfigTest.theFileIsTheBootstrapsShapeWithABasicIdSecretPerHost (one host in the Go port).
func TestWriteCredentialsShapeAndPermissions(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	c := New("docker", time.Second, nil)
	if err := c.WriteCredentials("registry.dev.localhost:8080/qits/glances", "dev-qits-system", "s3cr3t"); err != nil {
		t.Fatal(err)
	}
	dir := c.DockerConfig()
	if dir == "" {
		t.Fatal("no DOCKER_CONFIG dir recorded")
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v %v", st.Mode(), err)
	}
	file := filepath.Join(dir, "config.json")
	fst, err := os.Stat(file)
	if err != nil || fst.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v %v", fst, err)
	}
	raw, _ := os.ReadFile(file)
	var doc struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := base64.StdEncoding.EncodeToString([]byte("dev-qits-system:s3cr3t"))
	if len(doc.Auths) != 1 || doc.Auths["registry.dev.localhost:8080"].Auth != want {
		t.Fatalf("config.json = %s", raw)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("stray files beside config.json: %v", entries)
	}
	// Env carries it to a child.
	env := c.Env()
	if env[len(env)-1] != "DOCKER_CONFIG="+dir {
		t.Fatalf("env tail %q", env[len(env)-1])
	}
}

func TestWriteCredentialsFailsWhenNoTempDir(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	c := New("docker", time.Second, nil)
	err := c.WriteCredentials("registry.dev.localhost:8080/x", "id", "secret")
	if err == nil || !strings.Contains(err.Error(), "create docker config dir") {
		t.Fatalf("got %v", err)
	}
	if c.DockerConfig() != "" {
		t.Fatal("a failed write recorded a config dir")
	}
}

// DockerClientConfigTest.theDockerChildIsPointedAtTheDirectoryOnlyOnceTheFileExists.
func TestChildSeesDockerConfigOnlyOnceSet(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", "")
	os.Unsetenv("DOCKER_CONFIG")
	c := New("sh", 5*time.Second, nil)
	argv := []string{"sh", "-c", `printf %s "${DOCKER_CONFIG-unset}"`}
	if res := c.Attempt(context.Background(), argv, 0); !res.OK() || res.Output != "unset" {
		t.Fatalf("before: %+v", res)
	}
	c.SetDockerConfig("/work/docker")
	if res := c.Attempt(context.Background(), argv, 0); res.Output != "/work/docker" {
		t.Fatalf("after: %+v", res)
	}
}

func TestAttemptOutcomes(t *testing.T) {
	ctx := context.Background()
	t.Run("empty argv", func(t *testing.T) {
		res := New("", time.Second, nil).Attempt(ctx, nil, 0)
		if res.OK() || res.ExitCode != -1 || res.Err == nil {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("success merges stdout and stderr", func(t *testing.T) {
		bin := script(t, `echo out; echo err >&2`)
		res := New(bin, 5*time.Second, nil).Attempt(ctx, []string{bin}, 0)
		if !res.OK() || !strings.Contains(res.Output, "out") || !strings.Contains(res.Output, "err") || res.Truncated {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("tail truncation keeps the end", func(t *testing.T) {
		bin := script(t, `printf 0123456789`)
		res := New(bin, 5*time.Second, nil).Attempt(ctx, []string{bin}, 4)
		if !res.OK() || res.Output != "6789" || !res.Truncated {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("non-zero exit", func(t *testing.T) {
		bin := script(t, `echo nope >&2; exit 3`)
		res := New(bin, 5*time.Second, nil).Attempt(ctx, []string{bin}, 0)
		if res.OK() || res.ExitCode != 3 || res.Err == nil || !strings.Contains(res.Output, "nope") {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("missing binary", func(t *testing.T) {
		res := New("", time.Second, nil).Attempt(ctx, []string{filepath.Join(t.TempDir(), "absent")}, 0)
		if res.OK() || res.ExitCode != -1 || res.Err == nil || res.TimedOut {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		bin := script(t, `exec sleep 5`)
		start := time.Now()
		res := New(bin, 150*time.Millisecond, nil).Attempt(ctx, []string{bin}, 0)
		if !res.TimedOut || res.OK() || res.ExitCode != -1 {
			t.Fatalf("%+v", res)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("timeout not enforced: %v", time.Since(start))
		}
	})
}

func TestRunAndUnavailable(t *testing.T) {
	ctx := context.Background()
	ok := script(t, `echo fine`)
	c := New(ok, 5*time.Second, nil)
	if out, err := c.Run(ctx, []string{ok}); err != nil || strings.TrimSpace(out) != "fine" {
		t.Fatalf("Run ok: %q %v", out, err)
	}

	fail := script(t, `echo "Cannot connect to the Docker daemon" >&2; exit 1`)
	_, err := c.Run(ctx, []string{fail, "info"})
	se := asSys(t, err)
	if se.Status != 503 || se.Code != syserr.DockerUnavailable || !strings.Contains(se.Message, "Cannot connect") {
		t.Fatalf("%+v", se)
	}

	// Unavailable's message fallbacks.
	timedOut := asSys(t, c.Unavailable([]string{"docker", "info"}, Result{TimedOut: true}))
	if !strings.Contains(timedOut.Message, "docker timed out after 5s: docker info") {
		t.Fatalf("%+v", timedOut)
	}
	fromErr := asSys(t, c.Unavailable([]string{"docker"}, Result{ExitCode: -1, Err: errors.New("exec: not found")}))
	if fromErr.Message != "exec: not found" {
		t.Fatalf("%+v", fromErr)
	}
	bare := asSys(t, c.Unavailable([]string{"docker"}, Result{ExitCode: 7}))
	if bare.Message != "docker exited 7" {
		t.Fatalf("%+v", bare)
	}
}

func TestJSONLinesAndParsers(t *testing.T) {
	ctx := context.Background()
	bin := script(t, `printf '{"a":1}\n\n  {"b":"x"}  \n'`)
	c := New(bin, 5*time.Second, nil)
	rows, err := c.JSONLines(ctx, []string{bin})
	if err != nil || len(rows) != 2 || rows[0]["a"] != float64(1) || rows[1]["b"] != "x" {
		t.Fatalf("%v %v", rows, err)
	}

	failing := script(t, `exit 1`)
	if _, err := c.JSONLines(ctx, []string{failing}); asSys(t, err).Status != 503 {
		t.Fatal("JSONLines must surface Run's refusal")
	}

	if _, err := c.ParseLines([]string{"docker", "ps"}, "{\"a\":1}\nWARNING: not json\n"); !strings.Contains(asSys(t, err).Message, "non-JSON output for docker ps") {
		t.Fatalf("%v", err)
	}

	arr, err := c.ParseArray(nil, ` [{"Id":"x"}] `)
	if err != nil || len(arr) != 1 || arr[0]["Id"] != "x" {
		t.Fatalf("%v %v", arr, err)
	}
	if arr, err := c.ParseArray(nil, "  \n"); err != nil || arr != nil {
		t.Fatalf("blank: %v %v", arr, err)
	}
	if _, err := c.ParseArray([]string{"docker", "inspect"}, "{not an array"); !strings.Contains(asSys(t, err).Message, "non-JSON inspect output for docker inspect") {
		t.Fatalf("%v", err)
	}
}
