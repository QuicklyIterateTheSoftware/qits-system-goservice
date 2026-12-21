package terminal

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
)

const await = 5 * time.Second

// fakeDocker copies the suite's fake docker CLI (testkit/testdata/fake-docker) into a temp dir.
// testkit itself imports this package, so it cannot be imported from an in-package test.
func fakeDocker(t *testing.T) (binary, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testkit", "testdata", "fake-docker", "docker"))
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: the fake appends to results.log from an EXIT trap after it logged the call,
	// so a call the test already saw in calls.log may still be writing when the test ends, and
	// t.TempDir's cleanup fails on "directory not empty". Removal retries until the child is done.
	dir, err = os.MkdirTemp("", "terminal-fake-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(await)
		for os.RemoveAll(dir) != nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	})
	binary = filepath.Join(dir, "docker")
	if err := os.WriteFile(binary, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	return binary, dir
}

func testConfig() config.Config {
	return config.Config{
		GlancesImageRepo:      "registry.qits.wohlben.eu/qits/glances",
		GlancesImageTag:       "4.5.6-full",
		TerminalOwner:         "qits-system-test",
		TerminalMaxSessions:   4,
		TerminalIdleTimeout:   15 * time.Minute,
		TerminalLingerTimeout: 2 * time.Second,
		TerminalReplayBytes:   65536,
		TerminalCloseTimeout:  5 * time.Second,
	}
}

type harness struct {
	m      *Sessions
	dir    string
	binary string
}

func newHarness(t *testing.T, mutate func(*config.Config)) *harness {
	t.Helper()
	bin, dir := fakeDocker(t)
	cfg := testConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	m := NewSessions(cfg, dockercli.New(bin, 5*time.Second, slog.Default()), nil)
	t.Cleanup(m.CloseAll)
	return &harness{m: m, dir: dir, binary: bin}
}

func (h *harness) calls() string {
	raw, _ := os.ReadFile(filepath.Join(h.dir, "calls.log"))
	return string(raw)
}

func (h *harness) awaitCall(t *testing.T, fragment string) {
	t.Helper()
	eventually(t, "docker call "+fragment, func() bool { return strings.Contains(h.calls(), fragment) })
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(await)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// capture is an OutputSink that records what it is written.
type capture struct {
	mu     sync.Mutex
	buf    strings.Builder
	closed bool
}

func (c *capture) Write(data string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.WriteString(data)
}

func (c *capture) IsOpen() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed
}

func (c *capture) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

func (c *capture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *capture) await(t *testing.T, needle string) {
	t.Helper()
	deadline := time.Now().Add(await)
	for time.Now().Before(deadline) {
		if strings.Contains(c.text(), needle) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected %q in: %q", needle, c.text())
}

// exits records an onExit callback.
type exits struct{ ch chan int }

func newExits() *exits { return &exits{ch: make(chan int, 4)} }

func (e *exits) fn(code int) { e.ch <- code }

func (e *exits) await(t *testing.T) int {
	t.Helper()
	select {
	case c := <-e.ch:
		return c
	case <-time.After(await):
		t.Fatal("the session never ended")
		return 0
	}
}
