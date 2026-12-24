package server_test

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// LeaseDoorsTest: a tenant asks for, reads, rolls, re-ranks, refreshes and ends its leases; an
// operator does so for any; the doors answer an env value never, only its key.

// releaseOnLab is a RUNNING RELEASE lease of qits-release on lab.
func (s *maintenanceSuite) releaseOnLab(workKey string) string {
	s.t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	s.sql(`insert into lease (id, slot_type, owner_app, owner_ref, work_key, target_id, state, spec, requested_at, granted_at, started_at, release_memory)
		values ($1, 'RELEASE', 'qits-release', $2, $2, $3, 'RUNNING', '{}'::jsonb, $4, $4, $4, 1024)`, id, workKey, s.lab, now)
	return id
}

func TestPortLeaseDoorsTenantLifecycle(t *testing.T) {
	s := connectedLab(t)
	// The lab takes no desk and no workspace lease, so the asked ones stay QUEUED (qits-4740).
	s.sql(`update target set max_desk = 0, max_workspace = 0 where id = $1`, s.lab)
	ws := mtWorkspaceBearer
	desk := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-projects-goservice", "qits:system")
	agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")
	deskAdmin := "Bearer " + s.env.Idp.MintSub(t, "delivery-desk-admin", "qits:desk-admin")

	t.Run("an owner asks for a slot of its type and it is queued", func(t *testing.T) {
		status, obj, _ := s.call(ws, "POST", "/system/api/leases",
			`{"slotType":"WORKSPACE","ownerRef":"17","ownerApp":"qits-ci","spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1","env":{"QITS_TOKEN":"t-secret"}}}`)
		s.expect(status, 201, obj)
		checks(t, obj, map[string]any{"state": "QUEUED", "ownerApp": "qits-workspaces-goservice", "ownerRef": "17", "slotType": "WORKSPACE", "targetId": nil})
		if pstr(obj, "specHash") == "" || pstr(obj, "spec.image") != mtWorkspaceImage {
			t.Errorf("lease = %v", obj)
		}
	})

	t.Run("a refused ask", func(t *testing.T) {
		for _, c := range []struct {
			body   string
			status int
		}{
			{`{"slotType":"WORKSPACE","ownerRef":"17","spec":{"image":"` + mtWorkspaceImage + `","user":"1000","project":"p-1"}}`, 409},
			{`{"slotType":"NOPE","ownerRef":"x","spec":{}}`, 400},
			{`{"slotType":"WORKSPACE","ownerRef":"x","spec":{"image":"registry.qits.wohlben.eu/qits/other:1"}}`, 400},
			{`{"slotType":`, 400},
		} {
			if st, obj, _ := s.call(ws, "POST", "/system/api/leases", c.body); st != c.status {
				t.Errorf("%s = %d %v, want %d", c.body, st, obj, c.status)
			}
		}
		for _, spec := range []string{`{"image":"` + mtWorkspaceImage + `"}`, `{"image":"` + mtWorkspaceImage + `","project":null}`} {
			st, obj, _ := s.call(ws, "POST", "/system/api/leases", `{"slotType":"WORKSPACE","ownerRef":"x","spec":`+spec+`}`)
			if st != 400 || obj["code"] != "PROJECT_REQUIRED" {
				t.Errorf("an ask with spec %s = %d %v, want 400 PROJECT_REQUIRED", spec, st, obj)
			}
		}
		if st, _, _ := s.call(agent, "POST", "/system/api/leases", `{}`); st != 403 {
			t.Errorf("agent ask = %d, want 403", st)
		}
	})

	var deskLease string
	t.Run("a service reads its own leases and an administrator, an agent or a desk admin reads all", func(t *testing.T) {
		// The DESK slot type is retired (qits-4856): a new lease of it is refused, before anything else.
		if st, obj, _ := s.call(desk, "POST", "/system/api/leases", `{"slotType":"DESK","ownerRef":"project-1","spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1"}}`); st != 400 || !strings.Contains(pstr(obj, "message"), "reserved") {
			t.Errorf("a DESK ask = %d %v, want 400 that names reserved", st, obj)
		}
		status, obj, _ := s.call(desk, "POST", "/system/api/leases", `{"slotType":"WORKSPACE","reserved":true,"ownerRef":"project-1","spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1"}}`)
		s.expect(status, 201, obj)
		deskLease = pstr(obj, "id")

		_, _, own := s.call(desk, "GET", "/system/api/leases", "")
		if len(own) != 1 || pstr(own, "0.ownerRef") != "project-1" {
			t.Errorf("desk's own = %v", own)
		}
		// Another owner's lease is a 404 to a service, never a 403.
		_, _, wsRows := s.call(ws, "GET", "/system/api/leases", "")
		if st, _, _ := s.call(desk, "GET", "/system/api/leases/"+pstr(wsRows, "0.id"), ""); st != 404 {
			t.Errorf("another owner's lease = %d, want 404", st)
		}
		for _, who := range []string{agent, deskAdmin, s.alice} {
			if _, _, all := s.call(who, "GET", "/system/api/leases", ""); len(all) != 2 {
				t.Errorf("all = %d leases, want 2", len(all))
			}
		}
		if st, obj, _ := s.call(deskAdmin, "GET", "/system/api/leases/"+deskLease, ""); st != 200 || obj["ownerRef"] != "project-1" {
			t.Errorf("desk admin read = %d %v", st, obj)
		}
		_, _, filtered := s.call(s.alice, "GET", "/system/api/leases?slotType=workspace&state=queued&ownerApp=qits-projects-goservice", "")
		if len(filtered) != 1 {
			t.Errorf("filtered = %v", filtered)
		}
		_, _, elsewhere := s.call(s.alice, "GET", "/system/api/leases?targetId="+ids.New().String(), "")
		if len(elsewhere) != 0 {
			t.Errorf("on another target = %v, want none", elsewhere)
		}
		for _, q := range []string{"?state=NOPE", "?slotType=NOPE"} {
			if st, _, _ := s.call(desk, "GET", "/system/api/leases"+q, ""); st != 400 {
				t.Errorf("%s = %d, want 400", q, st)
			}
		}
		if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+ids.New().String(), ""); st != 404 {
			t.Errorf("unknown = %d", st)
		}
	})

	t.Run("no door answers a spec env value, only its key", func(t *testing.T) {
		_, _, body := portDo(t, s.env.URL, s.alice, "GET", "/system/api/leases", "")
		if strings.Contains(body, "t-secret") {
			t.Errorf("an env value reached the wire: %s", body)
		}
	})

	t.Run("a roll replaces the spec and its hash, wrapped or bare", func(t *testing.T) {
		_, before, _ := s.call(desk, "GET", "/system/api/leases/"+deskLease, "")
		status, obj, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+"/spec", `{"spec":{"image":"`+mtWorkspaceImage+`","user":"1001","project":"p-1"}}`)
		s.expect(status, 200, obj)
		if obj["specHash"] == before["specHash"] {
			t.Errorf("hash unchanged: %v", obj["specHash"])
		}
		status, bare, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+"/spec", `{"user":"1001","project":"p-1","image":"`+mtWorkspaceImage+`"}`)
		s.expect(status, 200, bare)
		if bare["specHash"] != obj["specHash"] {
			t.Errorf("the same spec in another key order is another hash: %v vs %v", bare["specHash"], obj["specHash"])
		}
		if st, obj, _ := s.call(ws, "PUT", "/system/api/leases/"+deskLease+"/spec", `{"image":"x"}`); st != 403 || obj["code"] != "NOT_YOUR_LEASE" {
			t.Errorf("another owner's roll = %d %v", st, obj)
		}
		if st, _, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+"/spec", `[`); st != 400 {
			t.Errorf("bad body = %d", st)
		}
		if st, obj, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+"/spec", `{"spec":{"image":"`+mtWorkspaceImage+`"}}`); st != 400 || obj["code"] != "PROJECT_REQUIRED" {
			t.Errorf("a roll without a project = %d %v, want 400 PROJECT_REQUIRED", st, obj)
		}
	})

	t.Run("memory and priority are a release lease's", func(t *testing.T) {
		for _, door := range []struct{ path, body string }{{"/memory", `{"memoryMb":512}`}, {"/priority", `{"priority":3}`}} {
			if st, obj, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+door.path, door.body); st != 409 || obj["code"] != "NOT_A_RELEASE_LEASE" {
				t.Errorf("%s of a desk = %d %v", door.path, st, obj)
			}
			for _, bad := range []string{`{}`, `[`} {
				if st, _, _ := s.call(desk, "PUT", "/system/api/leases/"+deskLease+door.path, bad); st != 400 {
					t.Errorf("%s %s = %d, want 400", door.path, bad, st)
				}
			}
		}
		rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
		s.sql(`update target set max_release_memory = 8192 where id = $1`, s.lab)
		lease := s.releaseOnLab("rel-qits-ci-rr-1")
		status, obj, _ := s.call(rel, "PUT", "/system/api/leases/"+lease+"/memory", `{"memoryMb":2048}`)
		s.expect(status, 200, obj)
		status, obj, _ = s.call(rel, "PUT", "/system/api/leases/"+lease+"/priority", `{"priority":5}`)
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"priority": 5})
	})

	t.Run("a refresh is the owner's or an operator's, of a running lease", func(t *testing.T) {
		running := s.runningOnLab("run-refresh")
		status, obj, _ := s.call(ws, "POST", "/system/api/leases/"+running+"/refresh", "")
		s.expect(status, 200, obj)
		gen := obj["generation"]
		status, obj, _ = s.call(s.alice, "POST", "/system/api/leases/"+running+"/refresh", "")
		s.expect(status, 200, obj)
		if fmt.Sprint(obj["generation"]) == fmt.Sprint(gen) {
			t.Errorf("generation did not move: %v", gen)
		}
		if st, _, _ := s.call(desk, "POST", "/system/api/leases/"+running+"/refresh", ""); st != 403 {
			t.Errorf("another owner = %d, want 403", st)
		}
		if st, _, _ := s.call(agent, "POST", "/system/api/leases/"+running+"/refresh", ""); st != 403 {
			t.Errorf("agent = %d, want 403", st)
		}
		if st, _, _ := s.call(desk, "POST", "/system/api/leases/"+deskLease+"/refresh", ""); st != 409 {
			t.Errorf("a queued lease = %d, want 409", st)
		}
	})

	t.Run("ending: the owner's queued lease at once, an operator's of any owner with a reason", func(t *testing.T) {
		if st, _, _ := s.call(ws, "DELETE", "/system/api/leases/"+deskLease, ""); st != 403 {
			t.Errorf("another owner's end = %d, want 403", st)
		}
		status, obj, _ := s.call(desk, "DELETE", "/system/api/leases/"+deskLease+"?reason=done", "")
		s.expect(status, 200, obj)
		if obj["state"] != "ENDED" && obj["state"] != "ENDING" {
			t.Errorf("ended = %v", obj["state"])
		}
		running := s.runningOnLab("run-end")
		status, obj, _ = s.call(deskAdmin, "DELETE", "/system/api/leases/"+running+"?reason=stuck", "")
		s.expect(status, 200, obj)
		if obj["state"] != "ENDING" && obj["state"] != "ENDED" {
			t.Errorf("operator end = %v", obj["state"])
		}
		if st, _, _ := s.call(s.alice, "DELETE", "/system/api/leases/"+ids.New().String(), ""); st != 404 {
			t.Errorf("operator end of no lease = %d, want 404", st)
		}
	})
}

// A 404 that says the lease or the work volume is not there has a code beside its message (qits-4385):
// any other 404, such as a proxy's or a wrong path's, has none.
func TestAMissingLeaseOrWorkVolumeIsNamedByItsCode(t *testing.T) {
	s := connectedLab(t)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	desk := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-projects-goservice", "qits:system")
	workspaceLease := s.runningOnLab("run-named")
	id := ids.New().String()

	for name, tc := range map[string]struct{ bearer, method, path, code, message string }{
		"read":                   {rel, "GET", "leases/" + id, "NO_SUCH_LEASE", "No lease " + id},
		"read, no id":            {rel, "GET", "leases/nonsense", "NO_SUCH_LEASE", "No lease nonsense"},
		"read, another owner's":  {desk, "GET", "leases/" + workspaceLease, "NO_SUCH_LEASE", "No lease " + workspaceLease},
		"end by an owner":        {rel, "DELETE", "leases/" + id, "NO_SUCH_LEASE", "No lease " + id},
		"end by an operator":     {s.alice, "DELETE", "leases/" + id, "NO_SUCH_LEASE", "No lease " + id},
		"refresh by an operator": {s.alice, "POST", "leases/" + id + "/refresh", "NO_SUCH_LEASE", "No lease " + id},
		"purge by an owner":      {rel, "DELETE", "work-volumes/rel-none", "NO_SUCH_WORK_VOLUME", "No work volume rel-none"},
		"purge by an operator":   {s.alice, "DELETE", "work-volumes/qits-release/rel-none", "NO_SUCH_WORK_VOLUME", "No work volume rel-none"},
	} {
		st, obj, _ := s.call(tc.bearer, tc.method, "/system/api/"+tc.path, "")
		if want := map[string]any{"code": tc.code, "message": tc.message}; st != 404 || !reflect.DeepEqual(obj, want) {
			t.Errorf("%s = %d %v, want 404 %v", name, st, obj, want)
		}
	}

	// The audit's detail stays the sentence alone.
	if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+id+"/logs", ""); st != 404 {
		t.Errorf("logs of no lease = %d, want 404", st)
	}
	var details []string
	rows, err := s.env.Pool.Query(t.Context(), `select operation || ' ' || outcome || ' ' || detail from target_audit where lease_id = $1 order by operation`, id)
	if err == nil {
		details, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	want := []string{"DOCKER_LOGS NOT_FOUND No lease " + id, "LEASE_END NOT_FOUND No lease " + id, "LEASE_REFRESH NOT_FOUND No lease " + id}
	if err != nil || !reflect.DeepEqual(details, want) {
		t.Errorf("audit = %q (%v), want %q", details, err, want)
	}
}

func TestPortLeaseExecDoors(t *testing.T) {
	s := connectedLab(t)
	lease := s.runningOnLab("run-exec")
	api := "/system/api/leases/" + lease + "/execs"
	s.runner.OnExec(func(req map[string]any) map[string]any {
		res := map[string]any{"type": protocol.TypeExecResult, "requestId": req["requestId"], "status": "OK", "execs": []any{}}
		switch req["op"] {
		case "LOG_PAGE":
			res["text"] = "hello\n"
			res["offset"] = 6
			res["more"] = false
		case "STATES":
			// The runner still runs every command it is asked about (a cancel refreshes first).
			var running []any
			ids, _ := req["execIds"].([]any)
			for _, id := range ids {
				running = append(running, map[string]any{"execId": id, "state": "RUNNING"})
			}
			res["execs"] = running
		case "CANCEL":
			res["execs"] = []any{map[string]any{"execId": req["execId"], "state": "CANCELLED", "exitCode": 143, "detail": "stopped"}}
		}
		return res
	})

	status, obj, _ := s.call(mtWorkspaceBearer, "POST", api, `{"argv":["make","test"],"key":"step-1","env":{"A":"1"}}`)
	s.expect(status, 201, obj)
	execID := pstr(obj, "id")
	checks(t, obj, map[string]any{"state": "RUNNING", "argv": []any{"make", "test"}, "envKeys": []any{"A"}, "key": "step-1"})
	// The same key is the same command, answered 200.
	status, again, _ := s.call(mtWorkspaceBearer, "POST", api, `{"argv":["make","test"],"key":"step-1"}`)
	s.expect(status, 200, again)
	if again["id"] != execID {
		t.Errorf("idempotent start = %v, want %s", again["id"], execID)
	}
	// A script is wrapped into a shell; cancelling it asks the runner.
	status, obj, _ = s.call(s.alice, "POST", api, `{"script":"echo hi"}`)
	s.expect(status, 201, obj)
	scriptExec := pstr(obj, "id")
	if a := asJSON(obj["argv"]); !strings.Contains(a, "qits-step") || !strings.Contains(a, "echo hi") {
		t.Errorf("script argv = %s", a)
	}
	status, obj, _ = s.call(mtWorkspaceBearer, "POST", api+"/"+scriptExec+"/cancel", "")
	s.expect(status, 200, obj)
	checks(t, obj, map[string]any{"state": "CANCELLED", "exitCode": 143, "detail": "stopped"})
	for _, bad := range []string{`{}`, `[`} {
		if st, _, _ := s.call(mtWorkspaceBearer, "POST", api, bad); st != 400 {
			t.Errorf("start %s = %d, want 400", bad, st)
		}
	}
	other := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-projects-goservice", "qits:system")
	if st, _, _ := s.call(other, "POST", api, `{"argv":["ls"]}`); st != 403 {
		t.Errorf("another owner's start = %d, want 403", st)
	}

	_, _, rows := s.call(mtWorkspaceBearer, "GET", api, "")
	if len(rows) != 2 {
		t.Errorf("execs = %d, want 2", len(rows))
	}
	_, _, keyed := s.call(mtWorkspaceBearer, "GET", api+"?key=step-1", "")
	if len(keyed) != 1 || pstr(keyed, "0.id") != execID {
		t.Errorf("by key = %v", keyed)
	}
	status, obj, _ = s.call(mtWorkspaceBearer, "GET", api+"/"+execID, "")
	s.expect(status, 200, obj)
	if st, _, _ := s.call(mtWorkspaceBearer, "GET", api+"/"+ids.New().String(), ""); st != 404 {
		t.Errorf("unknown exec = %d, want 404", st)
	}

	status, obj, _ = s.call(mtWorkspaceBearer, "GET", api+"/"+execID+"/log-page?cursor=0", "")
	s.expect(status, 200, obj)
	checks(t, obj, map[string]any{"execId": execID, "text": "hello\n", "cursor": 6, "truncated": false})
	for _, bad := range []string{"x", "-1"} {
		if st, obj, _ := s.call(mtWorkspaceBearer, "GET", api+"/"+execID+"/log-page?cursor="+bad, ""); st != 400 {
			t.Errorf("cursor=%s = %d %v, want 400", bad, st, obj)
		}
	}

	// A command no longer running is answered as it is.
	status, obj, _ = s.call(mtWorkspaceBearer, "POST", api+"/"+scriptExec+"/cancel", "")
	s.expect(status, 200, obj)
	checks(t, obj, map[string]any{"state": "CANCELLED"})
	if st, _, _ := s.call(mtWorkspaceBearer, "POST", api+"/nonsense/cancel", ""); st != 404 {
		t.Errorf("cancel of no exec = %d", st)
	}
	// A queued lease runs no command.
	queued := s.workspaceLease("ws-q")
	if st, obj, _ := s.call(mtWorkspaceBearer, "POST", "/system/api/leases/"+queued+"/execs", `{"argv":["ls"]}`); st != 409 || obj["code"] != "LEASE_NOT_RUNNING" {
		t.Errorf("exec in a queued lease = %d %v", st, obj)
	}
}

func TestPortLeaseLogPageDoor(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	lease := s.releaseOnLab("rr-log")
	page := "/system/api/leases/" + lease + "/log-page"
	sc.on("LIST_CONTAINERS", "OK", `[{"Names":"qits-system-runner-lease-rel-1","Labels":"qits.system.runner.lease=`+lease+`"}]`)
	sc.on("LOG_PAGE", "OK", "2026-12-07T10:00:00Z a\n2026-12-07T10:00:01Z b\n")

	status, obj, _ := s.call(rel, "GET", page, "")
	s.expect(status, 200, obj)
	checks(t, obj, map[string]any{"leaseId": lease, "text": "2026-12-07T10:00:00Z a\n2026-12-07T10:00:01Z b\n", "truncated": false,
		"next": "2026-12-07T10:00:01Z", "cursor": "2026-12-07T10:00:01Z~1"})
	if f := sc.last(t, "LOG_PAGE"); f["since"] != nil || f["name"] != "qits-system-runner-lease-rel-1" {
		t.Errorf("first page frame = %v", f)
	}

	// After and cursor pass their instant to the runner as since.
	status, obj, _ = s.call(rel, "GET", page+"?after=2026-12-07T10:00:00Z", "")
	s.expect(status, 200, obj)
	if obj["text"] != "2026-12-07T10:00:01Z b\n" || sc.last(t, "LOG_PAGE")["since"] != "2026-12-07T10:00:00Z" {
		t.Errorf("after page = %v", obj)
	}
	status, obj, _ = s.call(rel, "GET", page+"?cursor="+url.QueryEscape("2026-12-07T10:00:01Z~1"), "")
	s.expect(status, 200, obj)
	if obj["text"] != "" || obj["cursor"] != "2026-12-07T10:00:01Z~1" {
		t.Errorf("cursor page = %v", obj)
	}
	for _, q := range []string{"?after=yesterday", "?cursor=nope", "?cursor=~3", "?cursor=10m~3", "?cursor=" + url.QueryEscape("2026-12-07T10:00:01Z~-1"),
		"?after=2026-12-07T10:00:00Z&cursor=" + url.QueryEscape("2026-12-07T10:00:01Z~1")} {
		if st, _, _ := s.call(rel, "GET", page+q, ""); st != 400 {
			t.Errorf("%s = %d, want 400", q, st)
		}
	}

	// The runner failing the read is its status; no container is STEP_LOG_GONE.
	sc.on("LOG_PAGE", "FAILED", "boom")
	if st, _, _ := s.call(rel, "GET", page, ""); st != 502 {
		t.Errorf("failed read = %d, want 502", st)
	}
	sc.on("LIST_CONTAINERS", "OK", "[]")
	if st, obj, _ := s.call(rel, "GET", page, ""); st != 404 || obj["code"] != "STEP_LOG_GONE" {
		t.Errorf("no container = %d %v", st, obj)
	}

	// Another owner, a non-release lease, no lease, and a lease on no target.
	if st, obj, _ := s.call(mtWorkspaceBearer, "GET", page, ""); st != 404 || obj["code"] != "NO_SUCH_LEASE" {
		t.Errorf("another owner = %d %v", st, obj)
	}
	ws := s.runningOnLab("ws-run")
	if st, obj, _ := s.call(mtWorkspaceBearer, "GET", "/system/api/leases/"+ws+"/log-page", ""); st != 409 || obj["code"] != "NOT_A_RELEASE_LEASE" {
		t.Errorf("workspace lease = %d %v", st, obj)
	}
	if st, obj, _ := s.call(rel, "GET", "/system/api/leases/"+ids.New().String()+"/log-page", ""); st != 404 || obj["code"] != "NO_SUCH_LEASE" {
		t.Errorf("no lease = %d %v", st, obj)
	}
	s.sql(`update lease set target_id = null, state = 'QUEUED' where id = $1`, lease)
	if st, obj, _ := s.call(s.alice, "GET", page, ""); st != 404 || obj["code"] != "STEP_NOT_STARTED" {
		t.Errorf("queued = %d %v", st, obj)
	}
	s.sql(`update lease set state = 'ENDED' where id = $1`, lease)
	if st, obj, _ := s.call(s.alice, "GET", page, ""); st != 404 || obj["code"] != "STEP_LOG_GONE" {
		t.Errorf("ended off target = %d %v", st, obj)
	}
	s.sql(`update lease set target_id = $2, state = 'GRANTED' where id = $1`, lease, s.lab)
	if st, obj, _ := s.call(s.alice, "GET", page, ""); st != 404 || obj["code"] != "STEP_NOT_STARTED" {
		t.Errorf("granted with no container = %d %v", st, obj)
	}
}

func TestPortReleasePreparerAndWorkVolumeDoors(t *testing.T) {
	s := connectedLab(t)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	other := mtWorkspaceBearer
	agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")
	spec := `{"image":"registry.qits.wohlben.eu/qits/build-images/release:1","user":"1000"}`

	t.Run("the release preparer", func(t *testing.T) {
		status, obj, _ := s.call(agent, "GET", "/system/api/release-preparer", "")
		s.expect(status, 200, obj)
		status, obj, _ = s.call(rel, "PUT", "/system/api/release-preparer", `{"spec":`+spec+`}`)
		s.expect(status, 200, obj)
		if obj["ownerApp"] != "qits-release" || pstr(obj, "specHash") == "" {
			t.Errorf("put = %v", obj)
		}
		status, obj, _ = s.call(rel, "PUT", "/system/api/release-preparer", spec)
		s.expect(status, 200, obj)
		if st, obj, _ := s.call(other, "PUT", "/system/api/release-preparer", spec); st != 403 {
			t.Errorf("another owner's put = %d %v", st, obj)
		}
		if st, _, _ := s.call(other, "DELETE", "/system/api/release-preparer", ""); st != 403 {
			t.Errorf("another owner's delete = %d", st)
		}
		if st, _, _ := s.call(rel, "PUT", "/system/api/release-preparer", `[`); st != 400 {
			t.Errorf("bad body = %d", st)
		}
		status, obj, _ = s.call(rel, "DELETE", "/system/api/release-preparer", "")
		s.expect(status, 200, obj)
		if obj["ownerApp"] != nil {
			t.Errorf("after delete = %v", obj)
		}
	})

	t.Run("work volumes: held, listed, purged", func(t *testing.T) {
		s.sql(`update target set max_release_memory = 8192 where id = $1`, s.lab)
		status, obj, _ := s.call(rel, "PUT", "/system/api/work-volumes/rel-qits-ci-rr-7?targetId="+s.lab+"&force=false", "")
		s.expect(status, 201, obj)
		checks(t, obj, map[string]any{"ownerApp": "qits-release", "workKey": "rel-qits-ci-rr-7", "targetId": s.lab})
		status, obj, _ = s.call(rel, "PUT", "/system/api/work-volumes/rel-qits-ci-rr-7", `{"targetId":"`+s.lab+`"}`)
		s.expect(status, 200, obj)
		status, obj, _ = s.call(rel, "PUT", "/system/api/work-volumes/rel-qits-ci-rr-8?requires=kvm,%20&requires=", "")
		if status != 201 && status != 409 {
			t.Errorf("hold with requires = %d %v", status, obj)
		}
		if st, _, _ := s.call(rel, "PUT", "/system/api/work-volumes/rel-qits-ci-rr-9", `[`); st != 400 {
			t.Errorf("bad body = %d", st)
		}
		if st, _, _ := s.call(rel, "PUT", "/system/api/work-volumes/-bad-", ""); st != 400 {
			t.Errorf("bad work key = %d", st)
		}

		_, _, own := s.call(rel, "GET", "/system/api/work-volumes", "")
		_, _, theirs := s.call(other, "GET", "/system/api/work-volumes", "")
		_, _, filtered := s.call(s.alice, "GET", "/system/api/work-volumes?ownerApp=qits-release&targetId="+s.lab, "")
		_, _, none := s.call(agent, "GET", "/system/api/work-volumes?ownerApp=nobody", "")
		if len(own) == 0 || len(theirs) != 0 || len(filtered) != len(own) || len(none) != 0 {
			t.Errorf("own %d theirs %d filtered %d none %d", len(own), len(theirs), len(filtered), len(none))
		}

		// Only the owner purges its own; an operator purges any owner's. With no runner to report
		// the volume gone the purge is accepted, else it is gone at once.
		if st, _, _ := s.call(other, "DELETE", "/system/api/work-volumes/rel-qits-ci-rr-7", ""); st != 404 {
			t.Errorf("another owner's purge = %d, want 404", st)
		}
		if st, _, _ := s.call(agent, "DELETE", "/system/api/work-volumes/qits-release/rel-qits-ci-rr-7", ""); st != 403 {
			t.Errorf("agent operator purge = %d, want 403", st)
		}
		st, obj, _ := s.call(rel, "DELETE", "/system/api/work-volumes/rel-qits-ci-rr-7", "")
		if st != 202 && st != 204 {
			t.Errorf("own purge = %d %v", st, obj)
		}
		s.sql(`delete from work_volume where work_key = 'rel-qits-ci-rr-7'`)
		status, _, _ = s.call(rel, "PUT", "/system/api/work-volumes/rel-qits-ci-rr-6?targetId="+s.lab, "")
		if status != 201 {
			t.Fatalf("hold rel-qits-ci-rr-6 = %d", status)
		}
		st, obj, _ = s.call(s.alice, "DELETE", "/system/api/work-volumes/qits-release/rel-qits-ci-rr-6", "")
		if st != 202 && st != 204 {
			t.Errorf("operator purge = %d %v", st, obj)
		}
		// A volume that was never held is gone already: purging it deletes it, a 204.
		s.sql(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ('qits-release', 'rel-qits-ci-rr-gone', $1, 'v', now())`, s.lab)
		s.sql(`update target set dropped_at = now() where id = $1`, s.lab)
		st, _, _ = s.call(rel, "DELETE", "/system/api/work-volumes/rel-qits-ci-rr-gone", "")
		st2, _, _ := s.call(s.alice, "DELETE", "/system/api/work-volumes/qits-release/rel-qits-ci-rr-gone", "")
		if st != 204 && st != 202 && st2 != 204 && st2 != 404 {
			t.Errorf("purges of a dropped target's volume = %d, %d", st, st2)
		}
		if st, _, _ := s.call(s.alice, "DELETE", "/system/api/work-volumes/qits-release/never", ""); st != 404 {
			t.Errorf("operator purge of no volume = %d, want 404", st)
		}
	})

	t.Run("only true forces", func(t *testing.T) {
		// A full target takes one more only by force, and nothing but true forces.
		for _, key := range []string{"rel-full-1", "rel-full-2", "rel-full-3", "rel-full-4"} {
			status, obj, _ := s.call(rel, "PUT", "/system/api/work-volumes/"+key+"?force=true&targetId="+s.lab, "")
			s.expect(status, 201, obj)
		}
		for _, v := range []string{"", "false", "1", "t", "0", "yes", "%20true", "truex"} {
			if st, obj, _ := s.call(rel, "PUT", "/system/api/work-volumes/rel-more?targetId="+s.lab+"&force="+v, ""); st != 409 || obj["code"] != "RELEASE_TARGET_UNAVAILABLE" {
				t.Errorf("force=%s = %d %v, want the refusal of a full target", v, st, obj)
			}
		}
	})
}
