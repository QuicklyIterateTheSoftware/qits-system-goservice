package terminal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const execTarget = "b248472f7a8e00bba8cd036232373baed8856d90eb77b06c53f3eb0b321fdb17"

func execLaunch() Launch {
	return Launch{Kind: KindExec, ContainerID: execTarget, ContainerName: "dev-qits-ci.1", Shell: "bash"}
}

func (h *harness) create(t *testing.T, l Launch) *Session {
	t.Helper()
	c, err := h.m.Create(l, "operator-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return c.Session
}

func refusal(t *testing.T, err error, status int, code string) {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != status || se.Code != code {
		t.Fatalf("want %d %q, got %v", status, code, err)
	}
}

// TerminalSessionTest.attachReplaysTheScrollbackInputRoundTripsAndExitFiresTheEndListener.
func TestAttachReplaysInputRoundTripsAndExitFiresTheEndListener(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, execLaunch())
	h.awaitCall(t, "exec -it "+execTarget+" bash")

	sink, ended := &capture{}, newExits()
	handle := h.m.Attach(s.id, sink, ended.fn)
	if handle == nil {
		t.Fatal("attach to a live session answered nil")
	}
	sink.await(t, "fake-terminal ready")
	handle.Input([]byte("hello\n"))
	sink.await(t, "echo:hello")

	// A late joiner gets the scrollback first.
	late := &capture{}
	lateHandle := h.m.Attach(s.id, late, nil)
	late.await(t, "echo:hello")
	if v := s.View(); v.AttachedClients != 2 {
		t.Fatalf("attached %d", v.AttachedClients)
	}
	lateHandle.Detach()

	handle.Input([]byte("exit\n"))
	if code := ended.await(t); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	sink.await(t, "bye")
	eventually(t, "the session to leave the registry", func() bool { _, ok := h.m.Get(s.id); return !ok })
	// After the end: no attach, input and resize are no-ops.
	if h.m.Attach(s.id, &capture{}, nil) != nil || s.attach(&capture{}, nil) != nil {
		t.Fatal("attached to an ended session")
	}
	handle.Input([]byte("ignored\n"))
	handle.Resize(100, 40)
}

func TestACrashReportsTheExitCode(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, execLaunch())
	sink, ended := &capture{}, newExits()
	handle := h.m.Attach(s.id, sink, ended.fn)
	sink.await(t, "fake-terminal ready")
	handle.Input([]byte("crash\n"))
	if code := ended.await(t); code != 3 {
		t.Fatalf("exit code %d, want 3", code)
	}
	// finish is idempotent.
	s.finish(9)
	if s.exitCode != 3 {
		t.Fatalf("second finish overwrote the code: %d", s.exitCode)
	}
}

// TerminalSessionTest.twoClientsSeeTheSameStreamAndDetachingOneLeavesTheOther.
func TestTwoClientsShareAStreamAndADetachedSinkStopsReceiving(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, execLaunch())
	first, second := &capture{}, &capture{}
	a := h.m.Attach(s.id, first, nil)
	b := h.m.Attach(s.id, second, nil)
	first.await(t, "fake-terminal ready")
	second.await(t, "fake-terminal ready")

	b.Detach()
	a.Input([]byte("shared\n"))
	first.await(t, "echo:shared")
	if strings.Contains(second.text(), "echo:shared") {
		t.Fatal("a detached sink kept receiving")
	}
	// A sink that reports itself closed is skipped, not written to.
	closed := &capture{}
	h.m.Attach(s.id, closed, nil)
	closed.close()
	before := closed.text()
	a.Input([]byte("more\n"))
	first.await(t, "echo:more")
	if closed.text() != before {
		t.Fatal("a closed sink was written to")
	}
}

// TerminalSocketTest.aResizeReachesTheChildAsSigwinch, at the session level.
func TestAResizeReachesTheChild(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, execLaunch())
	sink := &capture{}
	handle := h.m.Attach(s.id, sink, nil)
	sink.await(t, "fake-terminal ready")
	handle.Resize(132, 50)
	// The fake's read builtin defers the trap until the next line arrives.
	handle.Input([]byte("nudge\n"))
	sink.await(t, "50 132")
}

// TerminalSessionTest.theRingIsBoundedAndKeepsTheRecentEnd.
func TestTheScrollbackIsBoundedAndKeepsTheRecentEnd(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.TerminalReplayBytes = 64 })
	s := h.create(t, execLaunch())
	sink := &capture{}
	handle := h.m.Attach(s.id, sink, nil)
	sink.await(t, "fake-terminal ready")
	for i := 0; i < 20; i++ {
		handle.Input([]byte("line-" + string(rune('a'+i)) + "\n"))
	}
	sink.await(t, "echo:line-t")
	late := &capture{}
	h.m.Attach(s.id, late, nil)
	replay := late.text()
	if len(replay) > 64 || !strings.Contains(replay, "line-t") || strings.Contains(replay, "fake-terminal ready") {
		t.Fatalf("replay (%d bytes): %q", len(replay), replay)
	}
}

// TerminalSessionTest.terminateEndsALingeringProcess + TerminalSocketTest.aDeleteEndsTheSocketToo.
func TestTerminateEndsTheSessionAndRemovesGlancesContainer(t *testing.T) {
	h := newHarness(t, nil)
	created, err := h.m.Create(Launch{Kind: KindGlances}, "operator-1")
	if err != nil || !created.Fresh {
		t.Fatalf("%+v %v", created, err)
	}
	s := created.Session
	name := s.containerName
	if !strings.HasPrefix(name, "qits-system-glances-") || name != "qits-system-glances-"+s.id.String()[:8] {
		t.Fatalf("container name %q", name)
	}
	h.awaitCall(t, "run --rm -it --name "+name+" --label qits.system.owner=qits-system-test --pid host --network host -v /var/run/docker.sock:/var/run/docker.sock:ro registry.qits.wohlben.eu/qits/glances:4.5.6-full")

	// Glances is a singleton: a second ask joins the first.
	again, err := h.m.Create(Launch{Kind: KindGlances}, "operator-2")
	if err != nil || again.Fresh || again.Session != s {
		t.Fatalf("second glances: %+v %v", again, err)
	}
	v := s.View()
	if v.Kind != KindGlances || v.Container != nil || v.Shell != nil || v.CreatedBy != "operator-1" || v.SocketPath != SocketPathPrefix+s.id.String() {
		t.Fatalf("view %+v", v)
	}

	sink, ended := &capture{}, newExits()
	h.m.Attach(s.id, sink, ended.fn)
	sink.await(t, "fake-terminal ready")
	if !h.m.Terminate(s.id) {
		t.Fatal("Terminate of a live session answered false")
	}
	if code := ended.await(t); code == 0 {
		t.Fatal("a terminated process exits non-zero")
	}
	h.awaitCall(t, "rm -f "+name)
	if h.m.Terminate(s.id) {
		t.Fatal("Terminate of an ended session answered true")
	}
	s.terminate() // idempotent
	if len(h.m.List()) != 0 {
		t.Fatal("terminated session still listed")
	}
}

func TestAGlancesSessionThatExitsRemovesItsContainer(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, Launch{Kind: KindGlances})
	sink, ended := &capture{}, newExits()
	handle := h.m.Attach(s.id, sink, ended.fn)
	sink.await(t, "fake-terminal ready")
	handle.Input([]byte("exit\n"))
	ended.await(t)
	h.awaitCall(t, "rm -f "+s.containerName)
}

func TestListViewsAndLimits(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.TerminalMaxSessions = 2 })
	a := h.create(t, execLaunch())
	time.Sleep(2 * time.Millisecond)
	b := h.create(t, Launch{Kind: KindExec, ContainerID: execTarget, ContainerName: "c"})

	list := h.m.List()
	if len(list) != 2 || list[0].ID != a.id.String() || list[1].ID != b.id.String() {
		t.Fatalf("list not in creation order: %+v", list)
	}
	v := list[0]
	if v.Kind != KindExec || v.Container == nil || v.Container.ID != execTarget || v.Container.Name != "dev-qits-ci.1" || v.Shell == nil || *v.Shell != "bash" {
		t.Fatalf("exec view %+v", v)
	}
	if *list[1].Shell != "sh" {
		t.Fatalf("the view must report the shell that runs: %q", *list[1].Shell)
	}
	h.awaitCall(t, "exec -it "+execTarget+" sh")

	// TerminalRefusalIT: the limit is a 409 TERMINAL_LIMIT_REACHED, glances included.
	_, err := h.m.Create(execLaunch(), "x")
	refusal(t, err, 409, syserr.TerminalLimitReached)
	_, err = h.m.Create(Launch{Kind: KindGlances}, "x")
	refusal(t, err, 409, syserr.TerminalLimitReached)

	if _, ok := h.m.Get(uuid.New()); ok {
		t.Fatal("unknown id found")
	}
	if h.m.Attach(uuid.New(), &capture{}, nil) != nil {
		t.Fatal("attached to an unknown id")
	}
}

func TestCreateRefusals(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.m.Create(Launch{Kind: "TELNET"}, "x")
	refusal(t, err, 400, "")

	broken := NewSessions(testConfig(), dockercli.New(filepath.Join(t.TempDir(), "no-docker"), time.Second, nil), nil)
	_, err = broken.Create(execLaunch(), "x")
	refusal(t, err, 503, syserr.TerminalUnavailable)
	if len(broken.List()) != 0 {
		t.Fatal("a failed start was registered")
	}
}

// TerminalLingerTest: the last viewer leaving ends a session after the linger; idle ends it too.
func TestReapLingerAndIdle(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.TerminalLingerTimeout = time.Minute
		c.TerminalIdleTimeout = time.Hour
	})
	glances := h.create(t, Launch{Kind: KindGlances})
	watched := h.create(t, execLaunch())
	idle := h.create(t, Launch{Kind: KindExec, ContainerID: execTarget, ContainerName: "idle"})

	viewer := h.m.Attach(glances.id, &capture{}, nil)
	h.m.Attach(watched.id, &capture{}, nil)
	h.m.Attach(idle.id, &capture{}, nil)
	viewer.Detach()

	now := time.Now()
	// Inside the grace nothing goes.
	h.m.Reap(now.Add(30 * time.Second))
	if len(h.m.List()) != 3 {
		t.Fatalf("reaped inside the grace: %d left", len(h.m.List()))
	}
	// A reattach inside the grace keeps it.
	again := h.m.Attach(glances.id, &capture{}, nil)
	h.m.Reap(now.Add(2 * time.Minute))
	if _, ok := h.m.Get(glances.id); !ok {
		t.Fatal("a reattached session was reaped")
	}
	again.Detach()
	h.m.Reap(time.Now().Add(2 * time.Minute))
	if _, ok := h.m.Get(glances.id); ok {
		t.Fatal("the unattached session outlived its linger")
	}
	h.awaitCall(t, "rm -f "+glances.containerName)

	// Attached sessions still go once idle for the idle timeout.
	h.m.Reap(time.Now().Add(2 * time.Hour))
	if len(h.m.List()) != 0 {
		t.Fatalf("idle sessions survived: %+v", h.m.List())
	}
}

func TestCloseAllEndsEverySession(t *testing.T) {
	h := newHarness(t, nil)
	a, b := h.create(t, execLaunch()), h.create(t, Launch{Kind: KindGlances})
	ea, eb := newExits(), newExits()
	h.m.Attach(a.id, &capture{}, ea.fn)
	h.m.Attach(b.id, &capture{}, eb.fn)
	h.m.CloseAll()
	ea.await(t)
	eb.await(t)
	if len(h.m.List()) != 0 {
		t.Fatal("sessions left after CloseAll")
	}
	h.awaitCall(t, "rm -f "+b.containerName)
}

func TestBootSweepRemovesOrphanedGlances(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, nil)
	// Nothing to sweep: only the listing runs.
	h.m.BootSweep(ctx)
	if !strings.Contains(h.calls(), "ps -aq --filter label=qits.system.owner=qits-system-test") || strings.Contains(h.calls(), "rm -f") {
		t.Fatalf("calls: %q", h.calls())
	}
	if err := os.WriteFile(filepath.Join(h.dir, "leftovers"), []byte("aaa111\n\nbbb222\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.m.BootSweep(ctx)
	if !strings.Contains(h.calls(), "rm -f aaa111 bbb222") {
		t.Fatalf("calls: %q", h.calls())
	}

	// No docker, or no owner: nothing at all.
	NewSessions(testConfig(), nil, nil).BootSweep(ctx)
	noOwner := newHarness(t, func(c *config.Config) { c.TerminalOwner = "" })
	noOwner.m.BootSweep(ctx)
	if noOwner.calls() != "" {
		t.Fatalf("swept without an owner: %q", noOwner.calls())
	}

	// docker down, or rm failing: logged, never fatal.
	down := filepath.Join(t.TempDir(), "docker")
	_ = os.WriteFile(down, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	NewSessions(testConfig(), dockercli.New(down, time.Second, nil), nil).BootSweep(ctx)
	rmFails := filepath.Join(t.TempDir(), "docker")
	_ = os.WriteFile(rmFails, []byte("#!/bin/sh\n[ \"$1\" = ps ] && echo orphan && exit 0\necho \"$*\" > \"$(dirname \"$0\")/rm-tried\"\nexit 1\n"), 0o755)
	NewSessions(testConfig(), dockercli.New(rmFails, time.Second, nil), nil).BootSweep(ctx)
	if raw, _ := os.ReadFile(filepath.Join(filepath.Dir(rmFails), "rm-tried")); !strings.Contains(string(raw), "rm -f orphan") {
		t.Fatalf("rm not attempted: %q", raw)
	}
}

func TestRemoveContainerWithoutDockerIsANoOp(t *testing.T) {
	m := NewSessions(testConfig(), nil, nil)
	m.removeContainer("qits-system-glances-x")
	m.removeContainer("")
	m.remove(uuid.New())
}

// TerminalFrame: what xterm.js sends.
func TestParseFrame(t *testing.T) {
	cases := []struct {
		raw  string
		want *Frame
	}{
		{`{"type":"data","data":"ls\r"}`, &Frame{Type: "data", Data: "ls\r"}},
		{`{"type":"data","data":""}`, &Frame{Type: "data"}},
		{`{"type":"data","data":5}`, nil},
		{`{"type":"data"}`, nil},
		{`{"type":"resize","cols":132,"rows":50}`, &Frame{Type: "resize", Cols: 132, Rows: 50}},
		{`{"type":"resize","cols":0,"rows":201}`, &Frame{Type: "resize", Cols: 80, Rows: 24}},
		{`{"type":"resize","cols":501,"rows":"x"}`, &Frame{Type: "resize", Cols: 80, Rows: 24}},
		{`{"type":"resize","cols":500,"rows":1}`, &Frame{Type: "resize", Cols: 500, Rows: 1}},
		{`{"type":"resize"}`, &Frame{Type: "resize", Cols: 80, Rows: 24}},
		{`{"type":"teleport"}`, nil},
		{`{}`, nil},
		{`this is not json`, nil},
		{`[1,2]`, nil},
	}
	for _, c := range cases {
		got := ParseFrame([]byte(c.raw))
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("ParseFrame(%s) = %+v, want %+v", c.raw, got, c.want)
		}
	}
}
