package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// LeaseLogPageTest (targets module): buildLogPage pages a RELEASE lease's step log by after or by
// cursor, losing no line when a page ends inside one instant.

const (
	lpLease = "00000000-0000-4000-8000-000000000002"
	lpS     = "2026-12-07T10:00:00.000000005Z"
)

var lpT = mustTime(lpS)

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func deref(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// lpCursor parses a cursor the way handleLeaseLogPage does; ok is false where the door says 400.
func lpCursor(c string) (time.Time, int64, bool) {
	idx := strings.LastIndexByte(c, '~')
	if idx <= 0 {
		return time.Time{}, 0, false
	}
	seen, perr := strconv.ParseInt(c[idx+1:], 10, 64)
	ts, terr := time.Parse(time.RFC3339Nano, c[:idx])
	if perr != nil || seen < 0 || terr != nil {
		return time.Time{}, 0, false
	}
	return ts, seen, true
}

func TestPortLogPageByAfter(t *testing.T) {
	after := func() (*time.Time, int64) { tt := lpT; return &tt, 1<<62 - 1 }

	// The first page is kept whole and next is its last line.
	page := buildLogPage(lpLease, "2026-12-07T10:00:00Z a\n"+lpS+" b\n", true, nil, 0)
	if page.LeaseID != lpLease || page.Text != "2026-12-07T10:00:00Z a\n"+lpS+" b\n" || !page.Truncated || deref(page.Next) != lpS {
		t.Errorf("first page = %+v next=%s", page, deref(page.Next))
	}

	// Lines at or before after are dropped.
	ft, fs := after()
	page = buildLogPage(lpLease, "2026-12-07T10:00:00.000000004Z old\n"+lpS+" read\n2026-12-07T10:00:00.000000006Z new\n", false, ft, fs)
	if page.Text != "2026-12-07T10:00:00.000000006Z new\n" || deref(page.Next) != "2026-12-07T10:00:00.000000006Z" || page.Truncated {
		t.Errorf("after page = %+v next=%s", page, deref(page.Next))
	}

	// An empty page keeps after, and no after is no next.
	ft, fs = after()
	if p := buildLogPage(lpLease, "", false, ft, fs); deref(p.Next) != lpS {
		t.Errorf("empty after page next = %s", deref(p.Next))
	}
	if p := buildLogPage(lpLease, "", false, nil, 0); p.Next != nil || p.Cursor != nil || p.Text != "" {
		t.Errorf("empty page = %+v", p)
	}

	// A full page all at after moves on by one nanosecond.
	ft, fs = after()
	page = buildLogPage(lpLease, lpS+" cut long line\n", true, ft, fs)
	if page.Text != "" || !page.Truncated || deref(page.Next) != "2026-12-07T10:00:00.000000006Z" {
		t.Errorf("full page at after = %+v next=%s", page, deref(page.Next))
	}

	// A line with no timestamp stops the drop and is skipped for next.
	ft, fs = after()
	page = buildLogPage(lpLease, "no stamp\n2026-12-07T10:00:01Z x\ntrailing\n", false, ft, fs)
	if page.Text != "no stamp\n2026-12-07T10:00:01Z x\ntrailing\n" || deref(page.Next) != "2026-12-07T10:00:01Z" {
		t.Errorf("unstamped = %+v next=%s", page, deref(page.Next))
	}

	// An after page answers a cursor that continues it.
	ft, fs = after()
	page = buildLogPage(lpLease, lpS+" read\n"+lpS+" read too\n2026-12-07T10:00:01Z new\n", false, ft, fs)
	if page.Text != "2026-12-07T10:00:01Z new\n" || deref(page.Cursor) != "2026-12-07T10:00:01Z~1" {
		t.Errorf("after cursor = %+v cursor=%s", page, deref(page.Cursor))
	}
	ft, fs = after()
	page = buildLogPage(lpLease, lpS+" read\n"+lpS+" read too\n", false, ft, fs)
	if page.Text != "" || deref(page.Cursor) != lpS+"~2" || deref(page.Next) != lpS {
		t.Errorf("every line at the instant asked counts as read: %+v cursor=%s", page, deref(page.Cursor))
	}
}

func TestPortLogPageStamps(t *testing.T) {
	if st := parseLineStamp(lpS + "\n"); st == nil || !st.Equal(lpT) {
		t.Errorf("stamp of a bare instant = %v", st)
	}
	for _, line := range []string{"\n", " x", "", "10m x\n"} {
		if st := parseLineStamp(line); st != nil {
			t.Errorf("stamp(%q) = %v, want none", line, st)
		}
	}
}

// lpRunner answers docker logs --since over log, at most perPage lines a page, truncated when more
// follows: what the runner's 1 MiB cap does.
func lpRunner(log []string, perPage int, from *time.Time, seen int64) (text string, truncated bool, cursor, next *string) {
	var since []string
	var current *time.Time
	for _, line := range log {
		if st := parseLineStamp(line); st != nil {
			current = st
		}
		if from == nil || current == nil || !current.Before(*from) {
			since = append(since, line)
		}
	}
	truncated = len(since) > perPage
	var b strings.Builder
	for i := 0; i < len(since) && i < perPage; i++ {
		b.WriteString(since[i] + "\n")
	}
	page := buildLogPage(lpLease, b.String(), truncated, from, seen)
	return page.Text, page.Truncated, page.Cursor, page.Next
}

func lpReadByCursor(t *testing.T, log []string, perPage int) string {
	var read strings.Builder
	var from *time.Time
	var seen int64
	for pages := 0; pages < 1000; pages++ {
		text, truncated, cursor, _ := lpRunner(log, perPage, from, seen)
		read.WriteString(text)
		if cursor != nil {
			ts, n, ok := lpCursor(*cursor)
			if !ok {
				t.Fatalf("page answered an unparseable cursor %q", *cursor)
			}
			from, seen = &ts, n
		}
		if !truncated {
			return read.String()
		}
	}
	t.Fatal("the paging did not end")
	return ""
}

func lpWhole(log []string) string { return strings.Join(log, "\n") + "\n" }

func TestPortLogPageByCursor(t *testing.T) {
	t.Run("a truncated page ending inside one instant loses no line", func(t *testing.T) {
		log := []string{"2026-12-07T10:00:00Z start", lpS + " one", lpS + " two", lpS + " three", lpS + " four", "2026-12-07T10:00:01Z after"}
		for perPage := 4; perPage <= len(log)+1; perPage++ {
			if got := lpReadByCursor(t, log, perPage); got != lpWhole(log) {
				t.Errorf("pages of %d lines read %q", perPage, got)
			}
		}
	})

	t.Run("a full page of one instant pages on without skipping", func(t *testing.T) {
		log := []string{"2026-12-07T10:00:00Z start", lpS + " zero", lpS + " one", lpS + " two", "2026-12-07T10:00:02Z done"}
		text, _, cursor, next := lpRunner(log, 3, nil, 0)
		if text != "2026-12-07T10:00:00Z start\n"+lpS+" zero\n"+lpS+" one\n" || deref(cursor) != lpS+"~2" {
			t.Fatalf("first = %q cursor %s", text, deref(cursor))
		}
		ts, n, _ := lpCursor(*cursor)
		text, truncated, cursor, _ := lpRunner(log, 3, &ts, n)
		if text != lpS+" two\n" || !truncated || deref(cursor) != lpS+"~3" {
			t.Fatalf("second = %q %v cursor %s", text, truncated, deref(cursor))
		}
		ts, n, _ = lpCursor(*cursor)
		text, _, cursor, _ = lpRunner(log, 3, &ts, n)
		if text != "" {
			t.Fatalf("third = %q, want a full page read already", text)
		}
		ts, n, _ = lpCursor(*cursor)
		text, truncated, _, _ = lpRunner(log, 3, &ts, n)
		if text != "2026-12-07T10:00:02Z done\n" || truncated {
			t.Fatalf("fourth = %q %v", text, truncated)
		}
		if got := lpReadByCursor(t, log, 3); got != lpWhole(log) {
			t.Errorf("read by cursor = %q", got)
		}
		// The same log read by after loses "two": the instant of a full page is moved past.
		at := mustTime(*next)
		text, _, _, next = lpRunner(log, 3, &at, 1<<62-1)
		if text != "" || deref(next) != "2026-12-07T10:00:00.000000006Z" {
			t.Errorf("by after = %q next %s", text, deref(next))
		}
	})

	t.Run("an empty page keeps the cursor and an empty log has none", func(t *testing.T) {
		tt := lpT
		if p := buildLogPage(lpLease, "", false, &tt, 4); deref(p.Cursor) != lpS+"~4" {
			t.Errorf("cursor = %s", deref(p.Cursor))
		}
	})

	t.Run("a full page of lines already read moves on by one nanosecond", func(t *testing.T) {
		tt := lpT
		p := buildLogPage(lpLease, lpS+" a\n"+lpS+" b\n", true, &tt, 2)
		if p.Text != "" || deref(p.Cursor) != "2026-12-07T10:00:00.000000006Z~0" {
			t.Errorf("page = %+v cursor %s", p, deref(p.Cursor))
		}
	})

	t.Run("a line without a timestamp counts at the instant before it", func(t *testing.T) {
		log := []string{lpS + " a", "continued", lpS + " b", "2026-12-07T10:00:01Z c"}
		text, _, cursor, _ := lpRunner(log, 2, nil, 0)
		if text != lpS+" a\ncontinued\n" || deref(cursor) != lpS+"~2" {
			t.Errorf("first = %q cursor %s", text, deref(cursor))
		}
		if got := lpReadByCursor(t, log, 3); got != lpWhole(log) {
			t.Errorf("read = %q", got)
		}
	})
}

func TestPortLeaseLabelAndDockerHelpers(t *testing.T) {
	if !hasLeaseLabel("a=b, qits.system.runner.lease=L1", "L1") || hasLeaseLabel("qits.system.runner.lease=L2", "L1") {
		t.Error("a label column names the lease by its exact pair")
	}
	if !hasLeaseLabel(map[string]any{"qits.system.runner.lease": "L1"}, "L1") || hasLeaseLabel(map[string]any{}, "L1") || hasLeaseLabel(42, "L1") {
		t.Error("a label map names the lease by its key")
	}
	if !isWebSocketRequest(mustUpgrade()) {
		t.Error("an Upgrade: websocket request is a socket request")
	}
}

func mustUpgrade() *http.Request {
	r := httptest.NewRequest("GET", "/system/api/terminals/x", nil)
	r.Header.Set("Upgrade", "WebSocket")
	return r
}

func sp(s string) *string { return &s }

func statusOf(t *testing.T, err error) int {
	t.Helper()
	var se *syserr.Error
	if !errors.As(err, &se) {
		t.Fatalf("error %v is no syserr.Error", err)
	}
	return se.Status
}

func asJSONText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TargetDockerDoorsTest's redaction and status rules, on the helpers that carry them.
func TestPortDockerAnswerParsing(t *testing.T) {
	for _, c := range []struct {
		body *string
		want string
	}{
		{nil, `[]`},
		{sp("  "), `[]`},
		{sp(`[{"Names":"a","Labels":{"QITS_TOKEN":"t","x":"y"}}]`), `[{"Labels":{"QITS_TOKEN":"***","x":"y"},"Names":"a"}]`},
		{sp("{\"Name\":\"a\"}\n\n{\"Name\":\"b\",\"Config\":{\"Env\":[\"GIT_PASSWORD=hunter22\",\"PATH=/bin\",7,\"=x\"]}}\n"),
			`[{"Name":"a"},{"Config":{"Env":["GIT_PASSWORD=***","PATH=/bin",7,"=x"]},"Name":"b"}]`},
	} {
		got, err := parseJSONLinesRedacted(c.body)
		if err != nil || asJSONText(got) != c.want {
			t.Errorf("lines(%v) = %s, %v; want %s", deref(c.body), asJSONText(got), err, c.want)
		}
	}
	for _, bad := range []string{"[not json", "{\"a\":1}\nnot json"} {
		if _, err := parseJSONLinesRedacted(sp(bad)); err == nil || statusOf(t, err) != 502 {
			t.Errorf("lines(%q) = %v, want 502", bad, err)
		}
	}

	for _, c := range []struct {
		body *string
		want string
	}{
		{nil, `{}`},
		{sp(`[{"Name":"/c","Config":{"Env":"not-a-list","Labels":{"qits.registry.auth":"Zm9v","lease":"l1"}}}]`),
			`{"Config":{"Env":"not-a-list","Labels":{"lease":"l1","qits.registry.auth":"***"}},"Name":"/c"}`},
		{sp(`{"volumes":[{"name":"v","sizeBytes":null}]}`), `{"volumes":[{"name":"v","sizeBytes":null}]}`},
	} {
		got, err := parseJSONObjectRedacted(c.body)
		if err != nil || asJSONText(got) != c.want {
			t.Errorf("object(%v) = %s, %v; want %s", deref(c.body), asJSONText(got), err, c.want)
		}
	}
	if _, err := parseJSONObjectRedacted(sp("{nope")); err == nil || statusOf(t, err) != 502 {
		t.Errorf("object of invalid JSON = %v, want 502", err)
	}

	for status, want := range map[string]int{"NOT_FOUND": 404, "REFUSED": 403, "TIMEOUT": 504, "FAILED": 502, "": 502} {
		if got := statusOf(t, mapDockerStatus(protocol.DockerResult{Status: status, Body: sp("detail")})); got != want {
			t.Errorf("mapDockerStatus(%q) = %d, want %d", status, got, want)
		}
	}
	if d := dockerDetail(protocol.DockerResult{Stderr: sp(" err "), Body: sp("body")}); d != "err" {
		t.Errorf("stderr wins: %q", d)
	}
	if d := dockerDetail(protocol.DockerResult{Stderr: sp(" "), Body: sp(" body ")}); d != "body" {
		t.Errorf("else the body: %q", d)
	}
	if d := dockerDetail(protocol.DockerResult{}); d != "" {
		t.Errorf("else nothing: %q", d)
	}
}

func TestPortCallerHelpers(t *testing.T) {
	for _, c := range []struct {
		header string
		tok    string
		ok     bool
	}{
		{"Bearer abc", "abc", true},
		{"bearer  abc ", "abc", true},
		{"Basic abc", "", false},
		{"Bearer ", "", false},
		{"Bearer", "", false},
		{"", "", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", c.header)
		if tok, ok := bearerToken(r); tok != c.tok || ok != c.ok {
			t.Errorf("bearerToken(%q) = %q %v", c.header, tok, ok)
		}
	}

	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Qits-Roles", " qits:admin , ,qits:agent")
	r.Header.Set("X-Qits-User", " someone ")
	if roles := callerRoles(r); len(roles) != 2 || roles[0] != "qits:admin" || roles[1] != "qits:agent" {
		t.Errorf("roles from header = %v", roles)
	}
	if !isOperator(r) || callerSubject(r) != "someone" {
		t.Errorf("header caller: operator=%v subject=%q", isOperator(r), callerSubject(r))
	}
	if op := callerOperator(r); op.Actor != "someone" || op.Roles != "qits:admin,qits:agent" {
		t.Errorf("operator = %+v", op)
	}
	bare := httptest.NewRequest("GET", "/", nil)
	if callerRoles(bare) != nil || callerSubject(bare) != "unknown" || isOperator(bare) {
		t.Error("a bare request has no roles, no subject and is no operator")
	}

	s := &Server{deps: Deps{}}
	s.deps.Config.Environment = "dev"
	s.deps.Config.AuthRequired = true
	if s.hasAnyRole(bare, rolesReadAll) {
		t.Error("with auth required a caller with no roles holds none")
	}
	s.deps.Config.AuthRequired = false
	if !s.hasAnyRole(bare, rolesOperator) {
		t.Error("without auth required a caller with no roles passes")
	}
	agent := httptest.NewRequest("GET", "/", nil)
	agent.Header.Set("X-Qits-Roles", "qits:agent")
	agent.Header.Set("X-Qits-User", "dev-qits-release")
	if s.hasAnyRole(agent, rolesOperator) || !s.hasAnyRole(agent, rolesReadAll) {
		t.Error("an agent reads and does not operate")
	}
	if s.ownerApp(agent) != "qits-release" {
		t.Errorf("ownerApp = %q", s.ownerApp(agent))
	}

	// decodeJSON: no body, an empty body, a body past what JSON reads, and an unreadable one.
	var dst map[string]any
	if err := decodeJSON(&http.Request{}, &dst); err != nil || dst != nil {
		t.Errorf("no body: %v %v", err, dst)
	}
	if err := decodeJSON(httptest.NewRequest("POST", "/", strings.NewReader("  ")), &dst); err != nil {
		t.Errorf("empty body: %v", err)
	}
	if err := decodeJSON(httptest.NewRequest("POST", "/", strings.NewReader("[1]")), &dst); err == nil || statusOf(t, err) != 400 {
		t.Errorf("wrong shape: %v", err)
	}
	if err := decodeJSON(httptest.NewRequest("POST", "/", io.NopCloser(failingReader{})), &dst); err == nil || statusOf(t, err) != 400 {
		t.Errorf("unreadable body: %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }
