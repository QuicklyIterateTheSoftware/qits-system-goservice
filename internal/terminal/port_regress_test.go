package terminal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// --- UTF-8 across PTY reads ---

// chunks records every write separately.
type chunks struct {
	mu  sync.Mutex
	all []string
}

func (c *chunks) Write(d string) { c.mu.Lock(); c.all = append(c.all, d); c.mu.Unlock() }
func (c *chunks) IsOpen() bool   { return true }
func (c *chunks) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.all...)
}

// scriptedSessions is a Sessions whose "docker" is body, ignoring its argv.
func scriptedSessions(t *testing.T, body string, mutate func(*config.Config)) *Sessions {
	t.Helper()
	p := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	m := NewSessions(cfg, dockercli.New(p, 5*time.Second, nil), nil)
	t.Cleanup(m.CloseAll)
	return m
}

// boxScript prints 4096 box-drawing characters in one burst (12288 bytes, so 4096-byte reads end
// mid-character), then five more each split across two writes with a pause in between.
const boxScript = `s='─'; i=0; while [ $i -lt 12 ]; do s="$s$s"; i=$((i+1)); done
printf '%s' "$s"
for i in 1 2 3 4 5; do printf '\342'; sleep 0.03; printf '\224\200'; done`

var boxWant = strings.Repeat("─", 4096+5)

func runToExit(t *testing.T, m *Sessions, sink OutputSink) {
	t.Helper()
	c, err := m.Create(execLaunch(), "x")
	if err != nil {
		t.Fatal(err)
	}
	ended := newExits()
	if m.Attach(c.Session.id, sink, ended.fn) == nil {
		t.Fatal("attach")
	}
	ended.await(t)
}

func TestMultibyteOutputAcrossManyReadsStaysWhole(t *testing.T) {
	m := scriptedSessions(t, boxScript, nil)
	sink := &chunks{}
	runToExit(t, m, sink)
	got := sink.snapshot()
	for i, c := range got {
		if !utf8.ValidString(c) {
			t.Fatalf("chunk %d of %d is not valid UTF-8: %q", i, len(got), c)
		}
	}
	if joined := strings.Join(got, ""); joined != boxWant {
		t.Fatalf("output altered: %d bytes, want %d (U+FFFD present: %v)", len(joined), len(boxWant), strings.ContainsRune(joined, utf8.RuneError))
	}
}

func TestAnIncompleteTrailingSequenceIsFlushedAsAReplacement(t *testing.T) {
	m := scriptedSessions(t, `printf 'ab\342\224'`, nil)
	sink := &chunks{}
	runToExit(t, m, sink)
	got := sink.snapshot()
	for _, c := range got {
		if !utf8.ValidString(c) {
			t.Fatalf("invalid chunk %q", c)
		}
	}
	if joined := strings.Join(got, ""); joined != "ab�" {
		t.Fatalf("got %q", joined)
	}
}

func TestEverySocketFrameIsValidUTF8(t *testing.T) {
	m := scriptedSessions(t, boxScript, nil)
	srv := newTerminalServer(t, m)
	c, err := m.Create(execLaunch(), "x")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), await)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+SocketPathPrefix+c.Session.id.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	var frames []string
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Fatalf("socket ended with %v", err)
			}
			break
		}
		if typ != websocket.MessageText || !utf8.Valid(data) {
			t.Fatalf("frame %d (type %v) is not valid UTF-8 text: %q", len(frames), typ, data)
		}
		frames = append(frames, string(data))
	}
	joined := strings.Join(frames, "")
	if !strings.HasPrefix(joined, boxWant) || !strings.Contains(joined[len(boxWant):], "[terminal exited (code 0)]") {
		t.Fatalf("frames altered the output (%d bytes)", len(joined))
	}
}

func TestTheScrollbackTrimCutsOnARuneBoundary(t *testing.T) {
	s := &Session{scrollMax: 10, sinks: map[*Handle]struct{}{}}
	s.broadcast(strings.Repeat("─", 5)) // 15 bytes; the last 10 start mid-character
	if !utf8.Valid(s.scrollback) || len(s.scrollback) > 10 || string(s.scrollback) != "───" {
		t.Fatalf("scrollback %q", s.scrollback)
	}
	s.broadcast("abc")
	if !utf8.Valid(s.scrollback) || string(s.scrollback) != "──abc" {
		t.Fatalf("scrollback %q", s.scrollback)
	}
}

func TestSplitUTF8(t *testing.T) {
	box := "─" // e2 94 80
	cases := []struct {
		in, text, rest string
	}{
		{"", "", ""},
		{"abc", "abc", ""},
		{box, box, ""},
		{"a" + box[:1], "a", box[:1]},
		{"a" + box[:2], "a", box[:2]},
		{box + "😀"[:3], box, "😀"[:3]},
		{"a\x80", "a�", ""},       // a stray continuation can never complete
		{"\xff", "�", ""},         // nor can a byte that is never UTF-8
		{"\xe2\x41", "�A", ""},    // broken sequence followed by ASCII
		{"\x80\x80\x80", "�", ""}, // only continuations within the look-back
		{"ab\xe2\x94\x80\x80", "ab" + box + "�", ""},
	}
	for _, c := range cases {
		text, rest := splitUTF8([]byte(c.in))
		if text != c.text || string(rest) != c.rest || !utf8.ValidString(text) {
			t.Errorf("splitUTF8(%q) = %q, %q; want %q, %q", c.in, text, rest, c.text, c.rest)
		}
	}
	if got := trimToRuneStart([]byte("\x80\x80\x80\x80x")); string(got) != "\x80\x80\x80\x80x" {
		t.Fatalf("trimToRuneStart gave up early: %q", got)
	}
}

// --- concurrent Create ---

func concurrently(n int, fn func()) {
	var start, done sync.WaitGroup
	start.Add(1)
	for i := 0; i < n; i++ {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			fn()
		}()
	}
	start.Done()
	done.Wait()
}

func TestConcurrentCreatesNeverExceedTheLimit(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.TerminalMaxSessions = 2 })
	var mu sync.Mutex
	ok, refused := 0, 0
	concurrently(16, func() {
		_, err := h.m.Create(execLaunch(), "x")
		mu.Lock()
		defer mu.Unlock()
		var se *syserr.Error
		switch {
		case err == nil:
			ok++
		case errors.As(err, &se) && se.Code == syserr.TerminalLimitReached:
			refused++
		default:
			t.Errorf("unexpected error %v", err)
		}
	})
	if ok != 2 || refused != 14 || len(h.m.List()) != 2 {
		t.Fatalf("ok=%d refused=%d live=%d, limit 2", ok, refused, len(h.m.List()))
	}
	h.m.mu.Lock()
	reserved := h.m.reserved
	h.m.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("reservations leaked: %d", reserved)
	}
}

func TestConcurrentGlancesCreatesMakeOneSession(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.TerminalMaxSessions = 32 })
	var mu sync.Mutex
	var fresh int
	sessions := map[*Session]bool{}
	concurrently(16, func() {
		c, err := h.m.Create(Launch{Kind: KindGlances}, "x")
		if err != nil {
			t.Errorf("Create: %v", err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		sessions[c.Session] = true
		if c.Fresh {
			fresh++
		}
	})
	if fresh != 1 || len(sessions) != 1 || len(h.m.List()) != 1 {
		t.Fatalf("fresh=%d distinct=%d live=%d, want one Glances session", fresh, len(sessions), len(h.m.List()))
	}
	h.awaitCall(t, "run --rm -it")
	if n := strings.Count(h.calls(), "run --rm -it"); n != 1 {
		t.Fatalf("%d glances containers started", n)
	}
}

func TestAFailedGlancesStartReleasesItsWaiters(t *testing.T) {
	m := NewSessions(testConfig(), dockercli.New(filepath.Join(t.TempDir(), "no-docker"), time.Second, nil), nil)
	var mu sync.Mutex
	failures := 0
	concurrently(8, func() {
		_, err := m.Create(Launch{Kind: KindGlances}, "x")
		var se *syserr.Error
		if errors.As(err, &se) && se.Code == syserr.TerminalUnavailable {
			mu.Lock()
			failures++
			mu.Unlock()
		}
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	if failures != 8 || m.reserved != 0 || m.glancesStarting != nil || len(m.sessions) != 0 {
		t.Fatalf("failures=%d reserved=%d starting=%v sessions=%d", failures, m.reserved, m.glancesStarting, len(m.sessions))
	}
}

func TestTheViewReportsTheShellThatRuns(t *testing.T) {
	h := newHarness(t, nil)
	s := h.create(t, Launch{Kind: KindExec, ContainerID: execTarget, ContainerName: "c"})
	h.awaitCall(t, "exec -it "+execTarget+" sh")
	if v := s.View(); v.Shell == nil || *v.Shell != "sh" {
		t.Fatalf("shell %v, want sh", v.Shell)
	}
}
