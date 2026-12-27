package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// TargetMaintenanceTest (qits-3705): a target's maintenance windows end to end — the doors, a
// target in maintenance taking no new lease and saying why, a window draining or ending the leases
// that run, a window that starts and ends by itself, the schedules, the events and the audit rows.

func TestMain(m *testing.M) { testkit.Main(m) }

const (
	mtWorkspaceImage  = "registry.qits.wohlben.eu/qits/workspace:2026.1"
	mtWorkspaceBearer = "Bearer qits_tok_maintenance-qits-workspaces"
	mtRelBearer       = "Bearer qits_tok_maintenance-qits-release"
	mtRunnerToken     = "Bearer qits_tok_maintenance-runner-lab"
)

// recordingOutbox keeps what the service publishes.
type recordingOutbox struct {
	mu     sync.Mutex
	events []recorded
}

type recorded struct {
	name    string
	payload any
}

func (o *recordingOutbox) Publish(_ context.Context, name string, payload any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, recorded{name, payload})
	return nil
}

func (o *recordingOutbox) started(targetID string) []targets.TargetMaintenanceStartedEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []targets.TargetMaintenanceStartedEvent
	for _, e := range o.events {
		if ev, ok := e.payload.(targets.TargetMaintenanceStartedEvent); ok && ev.TargetID == targetID {
			out = append(out, ev)
		}
	}
	return out
}

func (o *recordingOutbox) ended(targetID string) []targets.TargetMaintenanceEndedEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []targets.TargetMaintenanceEndedEvent
	for _, e := range o.events {
		if ev, ok := e.payload.(targets.TargetMaintenanceEndedEvent); ok && ev.TargetID == targetID {
			out = append(out, ev)
		}
	}
	return out
}

type maintenanceSuite struct {
	t      *testing.T
	env    *testkit.Env
	bus    *recordingOutbox
	lab    string
	alice  string
	runner *testkit.FakeRunner
}

// connectedLab is a target lab of 4 slots, its runner connected.
func connectedLab(t *testing.T, mods ...func(*config.Config)) *maintenanceSuite {
	t.Helper()
	env := testkit.Start(t, mods...)
	bus := &recordingOutbox{}
	env.Targets.Events().SetOutbox(bus)
	s := &maintenanceSuite{t: t, env: env, bus: bus, lab: ids.New().String()}
	s.alice = "Bearer " + env.Idp.MintSub(t, "alice", "qits:admin")
	now := time.Now().UTC()
	s.sql(`insert into target (id, name, slots_total, slots_reported, client_id, registered_at, created_at, login_claude)
		values ($1, 'lab', 4, 4, 'client-lab', $2, $2, 'PRESENT')`, s.lab, now)
	env.Idp.GrantBearer(mtRunnerToken, "client-lab", "qits:target-runner")
	s.runner = env.DialRunner(t, mtRunnerToken)
	if err := s.runner.Hello(4, "qits-system-runner-dot-claude-lab"); err != nil {
		t.Fatalf("runner hello: %v", err)
	}
	s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })
	// A workspace names its project, and goes only to a runner that keeps projects' sessions apart.
	s.sql(`update target set capabilities = coalesce(capabilities, '{}'::jsonb) || '{"projectSessions":true}'::jsonb where id=$1`, s.lab)
	env.Idp.GrantBearer(mtWorkspaceBearer, "dev-qits-workspaces-goservice", "qits:system")
	return s
}

func (s *maintenanceSuite) sql(query string, args ...any) {
	s.t.Helper()
	if _, err := s.env.Pool.Exec(context.Background(), query, args...); err != nil {
		s.t.Fatalf("exec %q: %v", query, err)
	}
}

func (s *maintenanceSuite) path() string {
	return "/system/api/targets/" + s.lab + "/maintenance"
}

// call answers status and the decoded JSON body (nil when empty).
func (s *maintenanceSuite) call(bearer, method, path, body string) (int, map[string]any, []any) {
	s.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, s.env.URL+path, reader)
	if err != nil {
		s.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", bearer)
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var obj map[string]any
	var arr []any
	if len(raw) > 0 {
		if raw[0] == '[' {
			_ = json.Unmarshal(raw, &arr)
		} else {
			_ = json.Unmarshal(raw, &obj)
		}
	}
	return resp.StatusCode, obj, arr
}

func (s *maintenanceSuite) expect(status int, want int, body map[string]any) {
	s.t.Helper()
	if status != want {
		s.t.Fatalf("status = %d, want %d; body = %v", status, want, body)
	}
}

// at reads a dotted path of a decoded JSON body.
func at(body any, path string) any {
	cur := body
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	return cur
}

func (s *maintenanceSuite) want(body map[string]any, path string, want any) {
	s.t.Helper()
	if got := at(body, path); fmt.Sprint(got) != fmt.Sprint(want) {
		s.t.Errorf("%s = %v, want %v", path, got, want)
	}
}

func (s *maintenanceSuite) workspaceLease(ownerRef string) string {
	s.t.Helper()
	status, body, _ := s.call(mtWorkspaceBearer, "POST", "/system/api/leases",
		`{"slotType":"WORKSPACE","ownerRef":"`+ownerRef+`","spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1"}}`)
	s.expect(status, 201, body)
	return body["id"].(string)
}

func (s *maintenanceSuite) runningOnLab(ownerRef string) string {
	s.t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	s.sql(`insert into lease (id, slot_type, owner_app, owner_ref, target_id, state, spec, requested_at, granted_at, started_at)
		values ($1, 'WORKSPACE', 'qits-workspaces-goservice', $2, $3, 'RUNNING', '{}'::jsonb, $4, $4, $4)`, id, ownerRef, s.lab, now)
	return id
}

func (s *maintenanceSuite) lease(id string) (state, detail string) {
	s.t.Helper()
	var d *string
	if err := s.env.Pool.QueryRow(context.Background(), `select state, detail from lease where id = $1`, id).Scan(&state, &d); err != nil {
		s.t.Fatalf("read lease %s: %v", id, err)
	}
	if d != nil {
		detail = *d
	}
	return state, detail
}

func (s *maintenanceSuite) pass() {
	s.t.Helper()
	if _, err := s.env.Targets.Pass(context.Background()); err != nil {
		s.t.Fatalf("allocation pass: %v", err)
	}
}

type auditRow struct {
	actor, outcome, args, detail string
	resource                     *string
}

func (s *maintenanceSuite) audit(operation string) []auditRow {
	s.t.Helper()
	rows, err := s.env.Pool.Query(context.Background(),
		`select actor, outcome, coalesce(args::text, ''), coalesce(detail, ''), resource from target_audit
		 where target_id = $1 and operation = $2 order by at, id`, s.lab, operation)
	if err != nil {
		s.t.Fatalf("read audit: %v", err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.actor, &r.outcome, &r.args, &r.detail, &r.resource); err != nil {
			s.t.Fatalf("scan audit: %v", err)
		}
		out = append(out, r)
	}
	return out
}

func (s *maintenanceSuite) auditOf(leaseID string) []auditRow {
	s.t.Helper()
	rows, err := s.env.Pool.Query(context.Background(),
		`select actor, outcome || ':' || operation, coalesce(args::text, ''), coalesce(detail, ''), resource from target_audit
		 where lease_id = $1 order by at, id`, leaseID)
	if err != nil {
		s.t.Fatalf("read audit: %v", err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.actor, &r.outcome, &r.args, &r.detail, &r.resource); err != nil {
			s.t.Fatalf("scan audit: %v", err)
		}
		out = append(out, r)
	}
	return out
}

// --- acceptance 1 and 4: no new lease, and the reads say maintenance --------------------------

func TestMaintenanceATargetInMaintenanceTakesNoNewLeaseSaysWhyAndTakesThemAgainWhenCleared(t *testing.T) {
	s := connectedLab(t)
	until := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	untilText := until.Format(time.RFC3339)
	status, body, _ := s.call(s.alice, "POST", s.path(), `{"until":"`+untilText+`","reason":"kernel upgrade"}`)
	s.expect(status, 200, body)
	s.want(body, "connected", true)
	s.want(body, "maintenance.active", true)
	s.want(body, "maintenance.kind", "AD_HOC")
	s.want(body, "maintenance.reason", "kernel upgrade")
	s.want(body, "maintenance.until", untilText)
	s.want(body, "maintenance.startedBy", "alice")
	s.want(body, "maintenance.leases", "DRAIN")
	if at(body, "maintenance.startedAt") == nil {
		t.Error("maintenance.startedAt is null")
	}
	s.want(body, "maintenanceWindow.active", true)
	s.want(body, "maintenanceWindow.setBy", "alice")
	s.want(body, "maintenanceWindow.leases", "DRAIN")
	if n := len(body["maintenanceSchedules"].([]any)); n != 0 {
		t.Errorf("maintenanceSchedules has %d", n)
	}
	started := s.bus.started(s.lab)
	if len(started) != 1 {
		t.Fatalf("started %d times", len(started))
	}
	if ev := started[0]; *ev.Kind != "AD_HOC" || *ev.Reason != "kernel upgrade" || !ev.Until.Equal(until) ||
		*ev.StartedBy != "alice" || ev.TargetName != "lab" {
		t.Errorf("started = %+v", ev)
	}

	queued := s.workspaceLease("run-1")
	s.pass()
	state, detail := s.lease(queued)
	if state != "QUEUED" {
		t.Errorf("lease is %s", state)
	}
	if !strings.HasPrefix(detail, "no target has a free WORKSPACE slot; target lab is in maintenance until ") ||
		!strings.HasSuffix(detail, " (kernel upgrade)") {
		t.Errorf("detail = %q", detail)
	}
	status, body, _ = s.call(s.alice, "GET", "/system/api/targets/capacity?slotType=WORKSPACE", "")
	s.expect(status, 200, body)
	first := body["targets"].([]any)[0]
	if at(first, "grantable") != float64(0) || !strings.Contains(fmt.Sprint(at(first, "detail")), "target lab is in maintenance until ") {
		t.Errorf("capacity = %v", first)
	}
	// A reread is the same: one announcement per maintenance.
	s.env.Targets.MaintenanceTick(context.Background(), time.Now())
	if n := len(s.bus.started(s.lab)); n != 1 {
		t.Errorf("started %d times after a sweep", n)
	}
	set := s.audit(targets.AuditMaintenanceSet)
	if len(set) != 1 || set[0].actor != "alice" || set[0].outcome != "SET" || !strings.Contains(set[0].args, "kernel upgrade") {
		t.Errorf("MAINTENANCE_SET = %+v", set)
	}

	// Acceptance 5: cleared, the window does not linger, and the target takes leases again.
	status, body, _ = s.call(s.alice, "DELETE", s.path(), "")
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", false)
	s.want(body, "maintenance.kind", nil)
	s.want(body, "maintenanceWindow", nil)
	ended := s.bus.ended(s.lab)
	if len(ended) != 1 || *ended[0].EndedBy != "alice" || !ended[0].StartedAt.Equal(*started[0].StartedAt) {
		t.Fatalf("ended = %+v", ended)
	}
	s.pass()
	if state, _ := s.lease(queued); state != "GRANTED" {
		t.Errorf("after the clear the lease is %s", state)
	}
	if clear := s.audit(targets.AuditMaintenanceClear); clear[0].outcome != "CLEARED" {
		t.Errorf("MAINTENANCE_CLEAR = %+v", clear)
	}
	// A second clear changes nothing, and says so.
	status, body, _ = s.call(s.alice, "DELETE", s.path(), "")
	s.expect(status, 200, body)
	if clear := s.audit(targets.AuditMaintenanceClear); len(clear) != 2 || clear[1].outcome != "NOOP" {
		t.Errorf("MAINTENANCE_CLEAR = %+v", clear)
	}
	if n := len(s.bus.ended(s.lab)); n != 1 {
		t.Errorf("ended %d times", n)
	}
}

// --- acceptance 2: drain or end ---------------------------------------------------------------

func TestMaintenanceADrainingWindowLetsRunningLeasesRun(t *testing.T) {
	s := connectedLab(t)
	running := s.runningOnLab("run-1")
	status, body, _ := s.call(s.alice, "POST", s.path(), `{}`)
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", true)
	s.want(body, "maintenance.until", nil)
	s.want(body, "maintenance.leases", "DRAIN")
	s.env.Targets.MaintenanceTick(context.Background(), time.Now().Add(time.Minute))
	if state, _ := s.lease(running); state != "RUNNING" {
		t.Errorf("lease is %s", state)
	}
}

func TestMaintenanceAnEndingWindowEndsRunningLeasesOnceAndRecordsWhy(t *testing.T) {
	s := connectedLab(t)
	running := s.runningOnLab("run-1")
	status, body, _ := s.call(s.alice, "POST", s.path(), `{"leases":"END","reason":"disk swap"}`)
	s.expect(status, 200, body)
	s.want(body, "maintenance.leases", "END")
	// The runner is there, so it goes ENDING and the runner reports the container gone.
	state, detail := s.lease(running)
	if state != "ENDING" || detail != "ended by alice: target lab went into maintenance (disk swap)" {
		t.Errorf("lease = %s %q", state, detail)
	}
	rows := s.auditOf(running)
	if len(rows) == 0 || rows[0].outcome != "ENDING:LEASE_END" || rows[0].actor != "alice" {
		t.Errorf("lease audit = %+v", rows)
	}
	// Once: a lease that runs there later (an operator's adoption, say) is left alone.
	later := s.runningOnLab("run-2")
	s.env.Targets.MaintenanceTick(context.Background(), time.Now().Add(time.Minute))
	if state, _ := s.lease(later); state != "RUNNING" {
		t.Errorf("the later lease is %s", state)
	}
}

// --- acceptance 3: by itself ------------------------------------------------------------------

func TestMaintenanceAFutureWindowStartsAndEndsByItself(t *testing.T) {
	s := connectedLab(t)
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(time.Hour)
	until := now.Add(2 * time.Hour)
	running := s.runningOnLab("run-1")
	status, body, _ := s.call(s.alice, "POST", s.path(),
		`{"startsAt":"`+from.Format(time.RFC3339)+`","until":"`+until.Format(time.RFC3339)+`","leases":"end"}`)
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", false)
	s.want(body, "maintenanceWindow.active", false)
	s.want(body, "maintenanceWindow.startsAt", from.Format(time.RFC3339))
	s.want(body, "maintenanceWindow.leases", "END")
	if state, _ := s.lease(running); state != "RUNNING" {
		t.Errorf("lease is %s before the window", state)
	}
	if n := len(s.bus.started(s.lab)); n != 0 {
		t.Errorf("started %d times before the window", n)
	}

	s.env.Targets.MaintenanceTick(context.Background(), from.Add(time.Second))
	started := s.bus.started(s.lab)
	if len(started) != 1 || !started[0].StartedAt.Equal(from) {
		t.Fatalf("started = %+v", started)
	}
	if state, _ := s.lease(running); state != "ENDING" {
		t.Errorf("lease is %s in the window", state)
	}

	s.env.Targets.MaintenanceTick(context.Background(), until)
	ended := s.bus.ended(s.lab)
	if len(ended) != 1 || ended[0].EndedBy != nil || !ended[0].EndedAt.Equal(until) {
		t.Fatalf("ended = %+v (by time, not by a person)", ended)
	}
	row, err := s.env.Q.GetTarget(context.Background(), s.lab)
	if err != nil {
		t.Fatal(err)
	}
	if row.MaintenanceStartsAt != nil || row.MaintenanceAnnouncedAt != nil {
		t.Errorf("a passed window lingers: %v %v", row.MaintenanceStartsAt, row.MaintenanceAnnouncedAt)
	}
	status, body, _ = s.call(s.alice, "GET", "/system/api/targets/"+s.lab, "")
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", false)
	s.want(body, "maintenanceWindow", nil)
}

// --- schedules --------------------------------------------------------------------------------

func TestMaintenanceAScheduleActiveNowHoldsTheTargetUntilItIsRemoved(t *testing.T) {
	s := connectedLab(t)
	tokyo, _ := targets.LoadMaintenanceZone("Asia/Tokyo")
	local := time.Now().In(tokyo).Truncate(time.Minute)
	start := local.Add(-time.Hour).Format("15:04")
	end := local.Add(time.Hour).Format("15:04")
	status, body, _ := s.call(s.alice, "POST", s.path()+"/schedules",
		`{"start":"`+start+`","end":"`+end+`","zone":"Asia/Tokyo","reason":"backups"}`)
	s.expect(status, 201, body)
	if n := len(body["days"].([]any)); n != 7 {
		t.Errorf("days = %v", body["days"])
	}
	s.want(body, "start", start)
	s.want(body, "end", end)
	s.want(body, "zone", "Asia/Tokyo")
	s.want(body, "createdBy", "alice")
	if body["nextStartsAt"] == nil {
		t.Error("nextStartsAt is null")
	}
	id := body["id"].(string)

	status, body, _ = s.call(s.alice, "GET", "/system/api/targets/"+s.lab, "")
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", true)
	s.want(body, "maintenance.kind", "SCHEDULED")
	s.want(body, "maintenance.scheduleId", id)
	s.want(body, "maintenance.reason", "backups")
	s.want(body, "maintenance.leases", "DRAIN")
	if schedules := body["maintenanceSchedules"].([]any); len(schedules) != 1 || at(schedules[0], "id") != id {
		t.Errorf("maintenanceSchedules = %v", schedules)
	}
	started := s.bus.started(s.lab)
	if len(started) != 1 || *started[0].Kind != "SCHEDULED" || *started[0].ScheduleID != id {
		t.Fatalf("started = %+v", started)
	}
	agent := "Bearer " + s.env.Idp.MintSub(t, "an-agent", "qits:agent")
	status, _, list := s.call(agent, "GET", s.path()+"/schedules", "")
	if status != 200 || len(list) != 1 {
		t.Errorf("an agent lists %d: %v", status, list)
	}

	queued := s.workspaceLease("run-1")
	s.pass()
	if _, detail := s.lease(queued); !strings.Contains(detail, "target lab is in maintenance until ") {
		t.Errorf("detail = %q", detail)
	}

	status, body, _ = s.call(s.alice, "DELETE", s.path()+"/schedules/"+id, "")
	s.expect(status, 204, body)
	if ended := s.bus.ended(s.lab); len(ended) != 1 || *ended[0].EndedBy != "alice" {
		t.Errorf("ended = %+v", ended)
	}
	s.pass()
	if state, _ := s.lease(queued); state != "GRANTED" {
		t.Errorf("after the removal the lease is %s", state)
	}
	status, body, _ = s.call(s.alice, "DELETE", s.path()+"/schedules/"+id, "")
	s.expect(status, 404, body)
	removes := s.audit(targets.AuditMaintenanceScheduleRemove)
	if len(removes) != 2 || removes[0].outcome != "REMOVED" || removes[1].outcome != "NOT_FOUND" {
		t.Errorf("MAINTENANCE_SCHEDULE_REMOVE = %+v", removes)
	}
	if adds := s.audit(targets.AuditMaintenanceScheduleAdd); len(adds) != 1 || adds[0].resource == nil {
		t.Errorf("MAINTENANCE_SCHEDULE_ADD = %+v", adds)
	}
}

func TestMaintenanceAScheduleOnOtherDaysHoldsNothingNow(t *testing.T) {
	s := connectedLab(t)
	// A whole day, three days from now: neither today's nor yesterday's.
	other := strings.ToLower(time.Now().UTC().AddDate(0, 0, 3).Weekday().String()[:3])
	status, body, _ := s.call(s.alice, "POST", s.path()+"/schedules",
		`{"days":["`+other+`"],"start":"00:00","end":"00:00","zone":"UTC"}`)
	s.expect(status, 201, body)
	if n := len(body["days"].([]any)); n != 1 {
		t.Errorf("days = %v", body["days"])
	}
	status, body, _ = s.call(s.alice, "GET", "/system/api/targets/"+s.lab, "")
	s.expect(status, 200, body)
	s.want(body, "maintenance.active", false)
}

// --- refusals ---------------------------------------------------------------------------------

func TestMaintenanceMalformedWindowsAreRefused(t *testing.T) {
	s := connectedLab(t)
	status, body, _ := s.call(s.alice, "POST", s.path(), `{"leases":"KILL"}`)
	s.expect(status, 400, body)
	if !strings.Contains(fmt.Sprint(body["message"]), "DRAIN") {
		t.Errorf("message = %v", body["message"])
	}
	status, body, _ = s.call(s.alice, "POST", s.path(), `{"until":"yesterday"}`)
	s.expect(status, 400, body)
	status, body, _ = s.call(s.alice, "POST", s.path(), `{"until":"`+time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)+`"}`)
	s.expect(status, 400, body)
	status, body, _ = s.call(s.alice, "POST", s.path()+"/schedules", `{"start":"22:00","end":"06:00","zone":"Mars/Olympus"}`)
	s.expect(status, 400, body)
	if !strings.Contains(fmt.Sprint(body["message"]), "time zone") {
		t.Errorf("message = %v", body["message"])
	}
	status, body, _ = s.call(s.alice, "POST", s.path()+"/schedules", `{"days":["FUNDAY"],"start":"22:00","end":"06:00","zone":"UTC"}`)
	s.expect(status, 400, body)
	status, body, _ = s.call(s.alice, "POST", s.path()+"/schedules", `{"start":"25:00","end":"06:00","zone":"UTC"}`)
	s.expect(status, 400, body)
	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/maintenance", `{}`)
	s.expect(status, 404, body)
	row, err := s.env.Q.GetTarget(context.Background(), s.lab)
	if err != nil {
		t.Fatal(err)
	}
	if row.MaintenanceStartsAt != nil {
		t.Error("a refused window was set")
	}
}

func TestMaintenanceOnlyWhoMayChangeATargetsSettingsMaySetAWindow(t *testing.T) {
	s := connectedLab(t)
	agent := "Bearer " + s.env.Idp.MintSub(t, "an-agent", "qits:agent")
	status, body, _ := s.call(agent, "POST", s.path(), `{}`)
	s.expect(status, 403, body)
	status, body, _ = s.call(agent, "DELETE", s.path(), "")
	s.expect(status, 403, body)
	deskAdmin := "Bearer " + s.env.Idp.MintSub(t, "a-desk-admin", "qits:desk-admin")
	status, body, _ = s.call(deskAdmin, "POST", s.path(), `{}`)
	s.expect(status, 200, body)
}

func TestMaintenanceAHoldThatNamesATargetInMaintenanceIsRefusedEvenByForce(t *testing.T) {
	s := connectedLab(t)
	s.sql(`update target set max_release_memory = 8000, memory_total_bytes = $2 where id = $1`, s.lab, int64(16)<<30)
	status, body, _ := s.call(s.alice, "POST", s.path(), `{"reason":"reboot"}`)
	s.expect(status, 200, body)
	s.env.Idp.GrantBearer(mtRelBearer, "dev-qits-release", "qits:system")
	status, body, _ = s.call(mtRelBearer, "PUT", "/system/api/work-volumes/rel-rr-1?targetId="+s.lab+"&force=true", "")
	s.expect(status, 409, body)
	s.want(body, "code", "RELEASE_TARGET_UNAVAILABLE")
	s.want(body, "message", "Target lab is in maintenance until cleared (reboot)")
}
