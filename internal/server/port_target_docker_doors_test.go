package server_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// TargetDockerDoorsTest: a target's remote docker doors relay one docker frame to the target's
// runner, answer what it says (redacted), map its statuses, and write one target_audit row a call.

const portLeaseContainer = "qits-system-runner-lease-abc-1"

// scripted answers each docker frame from a queue keyed by op, and keeps every frame it was sent.
type scripted struct {
	g       gcRunner
	answers map[string]func(req map[string]any) map[string]any
}

func scriptRunner(s *maintenanceSuite) *scripted {
	sc := &scripted{answers: map[string]func(map[string]any) map[string]any{}}
	sc.g.install(s, func(req map[string]any) map[string]any {
		if a, ok := sc.answers[fmt.Sprint(req["op"])]; ok {
			return a(req)
		}
		return dockerResult(req, "FAILED", "unscripted op "+fmt.Sprint(req["op"]))
	})
	return sc
}

func (sc *scripted) on(op, status, body string) {
	sc.answers[op] = func(req map[string]any) map[string]any { return dockerResult(req, status, body) }
}

func (sc *scripted) last(t *testing.T, op string) map[string]any {
	t.Helper()
	frames := sc.g.sent()
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i]["op"] == op {
			return frames[i]
		}
	}
	t.Fatalf("no %s frame among %d", op, len(frames))
	return nil
}

func (s *maintenanceSuite) labAudit() []map[string]any {
	s.t.Helper()
	_, _, rows := s.call(s.alice, "GET", "/system/api/targets/"+s.lab+"/docker/audit?limit=500", "")
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.(map[string]any))
	}
	return out
}

func TestPortTargetDockerDoorsRelayRedactAndAudit(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	api := "/system/api/targets/" + s.lab + "/docker"
	op := s.alice

	t.Run("a listing is one docker frame, its labels redacted, and one audit row", func(t *testing.T) {
		sc.on("LIST_CONTAINERS", "OK", `[{"Names":"`+portLeaseContainer+`","Labels":{"qits.system.runner":"`+s.lab+`","QITS_TOKEN":"tok-abcdef"}}]`)
		status, body := s.rawCall(op, "GET", api+"/containers", "")
		if status != 200 || strings.Contains(body, "tok-abcdef") || !strings.Contains(body, `"QITS_TOKEN":"***"`) {
			t.Fatalf("list = %d %s", status, body)
		}
		if f := sc.last(t, "LIST_CONTAINERS"); f["name"] != nil {
			t.Errorf("a listing names nothing: %v", f["name"])
		}
		rows := s.audit("DOCKER_LIST_CONTAINERS")
		if len(rows) != 1 || rows[0].outcome != "OK" || rows[0].actor != "alice" || rows[0].resource != nil || rows[0].args != "" {
			t.Errorf("audit = %+v", rows)
		}
	})

	t.Run("an inspect by the target's name redacts env and label values by secret key", func(t *testing.T) {
		sc.on("INSPECT_CONTAINER", "OK", `{"Name":"/`+portLeaseContainer+`","Config":{"Env":["PATH=/bin","GIT_PASSWORD=hunter22"],"Labels":{"qits.registry.auth":"Zm9v","qits.system.runner.lease":"l1"}}}`)
		deskAdmin := "Bearer " + s.env.Idp.MintSub(t, "delivery-desk-admin", "qits:desk-admin")
		status, body := s.rawCall(deskAdmin, "GET", "/system/api/targets/lab/docker/containers/"+portLeaseContainer, "")
		if status != 200 || strings.Contains(body, "hunter22") {
			t.Fatalf("inspect = %d %s", status, body)
		}
		doc := portDecode(body)
		checks(t, doc, map[string]any{"Config.Env": []any{"PATH=/bin", "GIT_PASSWORD=***"}})
		if lbl := pat(doc, "Config.Labels").(map[string]any); lbl["qits.registry.auth"] != "***" || lbl["qits.system.runner.lease"] != "l1" {
			t.Errorf("labels = %v", lbl)
		}
		if f := sc.last(t, "INSPECT_CONTAINER"); f["name"] != portLeaseContainer {
			t.Errorf("frame name = %v", f["name"])
		}
		rows := s.audit("DOCKER_INSPECT_CONTAINER")
		if len(rows) != 1 || rows[0].resource == nil || *rows[0].resource != portLeaseContainer || rows[0].actor != "delivery-desk-admin" {
			t.Errorf("audit = %+v", rows)
		}
	})

	t.Run("a log is plain text with the truncation header", func(t *testing.T) {
		sc.on("LOGS", "OK", "line 1\nline 2\n")
		sc.answers["LOGS"] = func(req map[string]any) map[string]any {
			a := dockerResult(req, "OK", "line 1\nline 2\n")
			a["truncated"] = true
			return a
		}
		status, hdr, text := portDo(t, s.env.URL, op, "GET", api+"/containers/"+portLeaseContainer+"/logs?tail=50&since=10m", "")
		if status != 200 || text != "line 1\nline 2\n" || hdr.Get("X-Qits-Truncated") != "true" || !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain") {
			t.Fatalf("logs = %d %v %q", status, hdr, text)
		}
		f := sc.last(t, "LOGS")
		if fmt.Sprint(f["tail"]) != "50" || f["since"] != "10m" {
			t.Errorf("frame tail/since = %v/%v", f["tail"], f["since"])
		}
		for _, bad := range []string{"0", "-1", "x"} {
			if st, _ := s.rawCall(op, "GET", api+"/containers/c/logs?tail="+bad, ""); st != 400 {
				t.Errorf("tail=%s = %d, want 400", bad, st)
			}
		}
	})

	t.Run("a log of a mebibyte arrives whole", func(t *testing.T) {
		output := strings.Repeat("0123456789abcdef\n", 64*1024)
		sc.on("LOGS", "OK", output)
		status, _, text := portDo(t, s.env.URL, op, "GET", api+"/containers/"+portLeaseContainer+"/logs?tail=50000", "")
		if status != 200 || text != output {
			t.Errorf("logs = %d, %d bytes, want %d", status, len(text), len(output))
		}
		if !s.env.Registry.Connected(s.lab) {
			t.Error("the connection was not kept")
		}
	})

	t.Run("an exec sends its argv and answers its exit and both streams", func(t *testing.T) {
		sc.answers["EXEC"] = func(req map[string]any) map[string]any {
			a := dockerResult(req, "OK", "total 0\n")
			a["exitCode"] = 2
			a["stderr"] = "ls: oops\n"
			return a
		}
		status, obj, _ := s.call(op, "POST", api+"/containers/"+portLeaseContainer+"/exec", `{"argv":["ls","-la","/work"],"timeoutSeconds":5}`)
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"exitCode": 2, "stdout": "total 0\n", "stderr": "ls: oops\n", "truncated": false})
		f := sc.last(t, "EXEC")
		if asJSON(f["argv"]) != `["ls","-la","/work"]` || fmt.Sprint(f["timeoutSeconds"]) != "5" {
			t.Errorf("frame argv/timeout = %v/%v", f["argv"], f["timeoutSeconds"])
		}
		// No exit code and no streams: -1 and empty text.
		sc.answers["EXEC"] = func(req map[string]any) map[string]any {
			return map[string]any{"type": protocol.TypeDockerResult, "requestId": req["requestId"], "status": "OK"}
		}
		status, obj, _ = s.call(op, "POST", api+"/containers/"+portLeaseContainer+"/exec", `{"argv":["true"]}`)
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"exitCode": -1, "stdout": "", "stderr": ""})
	})

	t.Run("an exec with no argv or a bad timeout is refused before anything is sent", func(t *testing.T) {
		before := len(sc.g.sent())
		for _, body := range []string{`{"argv":[]}`, `{}`, `{"argv":["ls"],"timeoutSeconds":0}`, `{"argv":"ls"}`} {
			if st, b := s.rawCall(op, "POST", api+"/containers/c/exec", body); st != 400 {
				t.Errorf("%s = %d %s, want 400", body, st, b)
			}
		}
		if n := len(sc.g.sent()) - before; n != 0 {
			t.Errorf("runner got %d frames for refused execs", n)
		}
	})

	t.Run("stop and remove answer the runner's output", func(t *testing.T) {
		sc.on("STOP", "OK", "  c1\n")
		sc.on("REMOVE", "OK", "")
		status, obj, _ := s.call(op, "POST", api+"/containers/c1/stop", "")
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"name": "c1", "output": "c1"})
		status, obj, _ = s.call(op, "DELETE", api+"/containers/c1", "")
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"name": "c1", "output": ""})
		sc.answers["REMOVE"] = func(req map[string]any) map[string]any {
			return map[string]any{"type": protocol.TypeDockerResult, "requestId": req["requestId"], "status": "OK"}
		}
		status, obj, _ = s.call(op, "POST", api+"/containers/c1/stop", "")
		s.expect(status, 200, obj)
		status, obj, _ = s.call(op, "DELETE", api+"/containers/c1", "")
		s.expect(status, 200, obj)
	})

	t.Run("volumes, a volume, disk usage and volume sizes are the runner's documents", func(t *testing.T) {
		sc.on("LIST_VOLUMES", "OK", `{"Name":"qits-system-runner-work-a"}`+"\n"+`{"Name":"qits-mirror"}`)
		sc.on("INSPECT_VOLUME", "OK", `[{"Name":"qits-system-runner-work-a","Labels":{"QITS_SECRET_X":"v"}}]`)
		sc.on("DISK_USAGE", "OK", `{"types":[{"Type":"Images","Reclaimable":"1.4GB (66%)"},{"Type":"Local Volumes","Size":"48MB"}]}`)
		sc.on("VOLUME_SIZES", "OK", `{"volumes":[{"name":"qits-system-runner-work-a","ownedBy":"label","sizeBytes":1500000000,"links":1},{"name":"qits-mirror","ownedBy":"mirror","sizeBytes":null,"links":null}]}`)

		_, _, arr := s.call(op, "GET", api+"/volumes", "")
		if len(arr) != 2 || pstr(arr, "1.Name") != "qits-mirror" {
			t.Errorf("volumes = %v", arr)
		}
		status, obj, _ := s.call(op, "GET", api+"/volumes/qits-system-runner-work-a", "")
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"Name": "qits-system-runner-work-a", "Labels.QITS_SECRET_X": "***"})
		status, obj, _ = s.call(op, "GET", api+"/disk-usage", "")
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"types.0.Type": "Images", "types.0.Reclaimable": "1.4GB (66%)", "types.1.Size": "48MB"})
		if f := sc.last(t, "DISK_USAGE"); f["name"] != nil {
			t.Errorf("disk usage names %v", f["name"])
		}
		status, obj, _ = s.call(op, "GET", api+"/volume-sizes", "")
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"volumes.0.sizeBytes": 1500000000, "volumes.0.links": 1, "volumes.1.ownedBy": "mirror", "volumes.1.sizeBytes": nil})
		for _, op := range []string{"DOCKER_LIST_VOLUMES", "DOCKER_INSPECT_VOLUME", "DOCKER_DISK_USAGE", "DOCKER_VOLUME_SIZES"} {
			if rows := s.audit(op); len(rows) != 1 || rows[0].outcome != "OK" {
				t.Errorf("%s audit = %+v", op, rows)
			}
		}
		// Answers that are not JSON are the runner's failure.
		sc.on("LIST_VOLUMES", "OK", "not json")
		sc.on("INSPECT_VOLUME", "OK", "{not json")
		sc.on("DISK_USAGE", "OK", "nope")
		sc.on("VOLUME_SIZES", "OK", "nope")
		sc.on("LIST_CONTAINERS", "OK", "[nope")
		sc.on("INSPECT_CONTAINER", "OK", "{nope")
		for _, path := range []string{"/volumes", "/volumes/v", "/disk-usage", "/volume-sizes", "/containers", "/containers/c"} {
			if st, obj, _ := s.call(op, "GET", api+path, ""); st != 502 || obj["code"] != "DOCKER_FAILED" {
				t.Errorf("%s with invalid JSON = %d %v, want 502 DOCKER_FAILED", path, st, obj)
			}
		}
	})

	t.Run("the runner's statuses are their HTTP answers and each is audited", func(t *testing.T) {
		sc.on("INSPECT_VOLUME", "NOT_FOUND", "no volume qits-system-runner-work-gone")
		sc.on("STOP", "REFUSED", "the runner's own container")
		sc.on("REMOVE", "FAILED", "Cannot connect to the Docker daemon")
		sc.on("VOLUME_SIZES", "REFUSED", "volume sizes refused")
		sc.on("LOGS", "TIMEOUT", "docker logs timed out")
		sc.on("EXEC", "NOT_FOUND", "no container")
		sc.on("LIST_CONTAINERS", "FAILED", "boom")
		sc.on("INSPECT_CONTAINER", "NOT_FOUND", "no such container")
		sc.on("LIST_VOLUMES", "FAILED", "boom")
		sc.on("DISK_USAGE", "FAILED", "boom")

		for _, c := range []struct {
			method, path, body string
			status             int
			code, msg          string
		}{
			{"GET", "/volumes/qits-system-runner-work-gone", "", 404, "", "no volume"},
			{"POST", "/containers/qits-system-runner-process/stop", "", 403, "DOCKER_REFUSED", ""},
			{"DELETE", "/containers/" + portLeaseContainer, "", 502, "DOCKER_FAILED", "Cannot connect to the Docker daemon"},
			{"GET", "/volume-sizes", "", 403, "DOCKER_REFUSED", ""},
			{"GET", "/containers/c/logs", "", 504, "DOCKER_TIMEOUT", ""},
			{"POST", "/containers/c/exec", `{"argv":["ls"]}`, 404, "", "no container"},
			{"GET", "/containers", "", 502, "DOCKER_FAILED", ""},
			{"GET", "/containers/c", "", 404, "", ""},
			{"GET", "/volumes", "", 502, "DOCKER_FAILED", ""},
			{"GET", "/disk-usage", "", 502, "DOCKER_FAILED", ""},
		} {
			st, obj, _ := s.call(op, c.method, api+c.path, c.body)
			if st != c.status || (c.code != "" && obj["code"] != c.code) || !strings.Contains(fmt.Sprint(obj["message"]), c.msg) {
				t.Errorf("%s %s = %d %v, want %d %s %q", c.method, c.path, st, obj, c.status, c.code, c.msg)
			}
		}
		rows := s.audit("DOCKER_INSPECT_VOLUME")
		if last := rows[len(rows)-1]; last.outcome != "NOT_FOUND" {
			t.Errorf("inspect volume audit = %+v", rows)
		}
		if rows := s.audit("DOCKER_REMOVE"); rows[len(rows)-1].outcome != "FAILED" {
			t.Errorf("remove audit = %+v", rows)
		}
	})

	t.Run("the audit reads the target's rows newest first", func(t *testing.T) {
		all := s.labAudit()
		if len(all) < 10 {
			t.Fatalf("audit has %d rows", len(all))
		}
		_, _, one := s.call(op, "GET", api+"/audit?limit=1", "")
		if len(one) != 1 || pstr(one, "0.id") != all[0]["id"] || pstr(one, "0.actor") == "" {
			t.Errorf("limit=1 = %v, want the newest of %v", one, all[0])
		}
		_, _, byName := s.call(op, "GET", "/system/api/targets/lab/docker/audit?limit=nonsense", "")
		if len(byName) != len(all) {
			t.Errorf("by name with an unreadable limit = %d rows, want %d", len(byName), len(all))
		}
		_, _, capped := s.call(op, "GET", api+"/audit?limit=100000", "")
		if len(capped) != len(all) {
			t.Errorf("a limit past 500 = %d rows", len(capped))
		}
		if st, _, _ := s.call(op, "GET", "/system/api/targets/nope/docker/audit", ""); st != 404 {
			t.Errorf("unknown target audit = %d, want 404", st)
		}
	})
}

func TestPortTargetDockerDoorsUnconnectedUnknownAndRoles(t *testing.T) {
	s := connectedLab(t)
	idle := ids.New().String()
	s.sql(`insert into target (id, name, slots_total, created_at) values ($1, 'idle', 2, $2)`, idle, time.Now().UTC())

	// A target with no live socket is a 409 and a row.
	status, obj, _ := s.call(s.alice, "GET", "/system/api/targets/idle/docker/containers", "")
	if status != 409 || obj["code"] != "TARGET_OFFLINE" {
		t.Errorf("unconnected = %d %v", status, obj)
	}
	var outcome string
	if err := s.env.Pool.QueryRow(t.Context(), `select outcome from target_audit where target_id = $1`, idle).Scan(&outcome); err != nil || outcome != "TARGET_OFFLINE" {
		t.Errorf("unconnected audit outcome = %q %v", outcome, err)
	}

	// An unknown target is a 404 on every docker door.
	for _, c := range []struct{ method, path string }{
		{"GET", "/containers"}, {"GET", "/containers/c"}, {"GET", "/containers/c/logs"}, {"POST", "/containers/c/exec"},
		{"POST", "/containers/c/stop"}, {"DELETE", "/containers/c"}, {"GET", "/volumes"}, {"GET", "/volumes/v"},
		{"GET", "/disk-usage"}, {"GET", "/volume-sizes"}, {"GET", "/audit"},
	} {
		if st, _, _ := s.call(s.alice, c.method, "/system/api/targets/no-such-box/docker"+c.path, `{"argv":["ls"]}`); st != 404 {
			t.Errorf("%s %s on an unknown target = %d, want 404", c.method, c.path, st)
		}
	}

	// Only the operator roles reach the docker doors; a refused role writes no row.
	before := len(s.labAudit())
	api := "/system/api/targets/" + s.lab + "/docker"
	agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")
	system := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-ci", "qits:system")
	desk := "Bearer " + s.env.Idp.MintSub(t, "delivery-desk", "qits:desk")
	for _, c := range []struct {
		bearer, path string
	}{
		{agent, api + "/containers"}, {agent, api + "/disk-usage"}, {agent, api + "/volume-sizes"},
		{system, api + "/containers"}, {desk, api + "/containers"},
		{agent, "/system/api/leases/" + ids.New().String() + "/logs"},
	} {
		if st, _, _ := s.call(c.bearer, "GET", c.path, ""); st != 403 {
			t.Errorf("GET %s = %d, want 403", c.path, st)
		}
	}
	for _, who := range []string{"qits:desk-admin", "qits:admin-agent"} {
		if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "x", who), "GET", api+"/audit", ""); st != 200 {
			t.Errorf("%s audit = %d, want 200", who, st)
		}
	}
	if after := len(s.labAudit()); after != before {
		t.Errorf("refused roles wrote %d rows", after-before)
	}
}

func TestPortLeaseLogsAreItsLabelledContainersLog(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	lease := s.runningOnLab("run-7")
	deskAdmin := "Bearer " + s.env.Idp.MintSub(t, "delivery-desk-admin", "qits:desk-admin")

	sc.on("LIST_CONTAINERS", "OK", `[{"Names":"qits-system-runner-lease-other-1","Labels":"qits.system.runner.lease=`+ids.New().String()+
		`"},{"Names":"/qits-system-runner-lease-mine-2,alias","Labels":"qits.system.runner=`+s.lab+`,qits.system.runner.lease=`+lease+`"}]`)
	sc.on("LOGS", "OK", "build ok\n")
	status, hdr, text := portDo(t, s.env.URL, deskAdmin, "GET", "/system/api/leases/"+lease+"/logs?tail=20&since=5m", "")
	if status != 200 || text != "build ok\n" || hdr.Get("X-Qits-Truncated") != "false" {
		t.Fatalf("lease logs = %d %q %v", status, text, hdr)
	}
	f := sc.last(t, "LOGS")
	if f["name"] != "qits-system-runner-lease-mine-2" || fmt.Sprint(f["tail"]) != "20" || f["since"] != "5m" {
		t.Errorf("logs frame = %v", f)
	}
	rows := s.auditOf(lease)
	if len(rows) != 1 || rows[0].outcome != "OK:DOCKER_LOGS" || rows[0].resource == nil || *rows[0].resource != "qits-system-runner-lease-mine-2" {
		t.Errorf("lease audit = %+v", rows)
	}

	// The listing as JSON lines with a label map finds it too.
	sc.on("LIST_CONTAINERS", "OK", `{"Names":"qits-system-runner-lease-mine-3","Labels":{"qits.system.runner.lease":"`+lease+`"}}`+"\nnot json\n")
	if st, _, _ := portDo(t, s.env.URL, s.alice, "GET", "/system/api/leases/"+lease+"/logs", ""); st != 200 {
		t.Errorf("json-lines listing = %d", st)
	}
	if f := sc.last(t, "LOGS"); f["name"] != "qits-system-runner-lease-mine-3" {
		t.Errorf("logs frame name = %v", f["name"])
	}

	// No container is a 404; a listing the runner fails is its status.
	sc.on("LIST_CONTAINERS", "OK", "[]")
	if st, obj, _ := s.call(s.alice, "GET", "/system/api/leases/"+lease+"/logs", ""); st != 404 || !strings.Contains(fmt.Sprint(obj["message"]), "has no container") {
		t.Errorf("no container = %d %v", st, obj)
	}
	sc.on("LIST_CONTAINERS", "FAILED", "boom")
	if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+lease+"/logs", ""); st != 502 {
		t.Errorf("listing failed = %d, want 502", st)
	}
	sc.on("LIST_CONTAINERS", "OK", `[{"Names":"c","Labels":"qits.system.runner.lease=`+lease+`"}]`)
	sc.on("LOGS", "FAILED", "boom")
	if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+lease+"/logs", ""); st != 502 {
		t.Errorf("logs failed = %d, want 502", st)
	}

	// No lease, and a lease on no target, are 404s with a row each.
	unknown := ids.New().String()
	if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+unknown+"/logs", ""); st != 404 {
		t.Errorf("unknown lease = %d", st)
	}
	queued := s.workspaceLease("ws-queued")
	if st, obj, _ := s.call(s.alice, "GET", "/system/api/leases/"+queued+"/logs", ""); st != 404 || !strings.Contains(fmt.Sprint(obj["message"]), "is on no target") {
		t.Errorf("queued lease = %d %v", st, obj)
	}
	if rows := s.auditOf(queued); len(rows) != 1 || rows[0].outcome != "NOT_FOUND:DOCKER_LOGS" {
		t.Errorf("queued audit = %+v", rows)
	}
	if st, _, _ := s.call(s.alice, "GET", "/system/api/leases/"+lease+"/logs?tail=0", ""); st != 400 {
		t.Errorf("tail=0 = %d, want 400", st)
	}
}

// Regression (fix in handlers_docker.go:redactValue): a listing row's Labels is docker's one
// "k=v,k=v" string, and a secret key's value in it was answered unmasked.
func TestPortRegressionListingLabelStringIsRedacted(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	sc.on("LIST_CONTAINERS", "OK", `[{"Names":"`+portLeaseContainer+`","Labels":"qits.system.runner=`+s.lab+`,QITS_TOKEN=tok-abcdef"}]`)
	status, body := s.rawCall(s.alice, "GET", "/system/api/targets/"+s.lab+"/docker/containers", "")
	if status != 200 {
		t.Fatalf("list = %d %s", status, body)
	}
	if got := pstr(portDecode(body), "0.Labels"); got != "qits.system.runner="+s.lab+",QITS_TOKEN=***" {
		t.Errorf("Labels = %q, want the token masked", got)
	}
}

// Regression (fix in handlers_docker.go:handleTargetDockerDiskUsage / handleTargetDockerVolumeSizes):
// an answer that is not the {"types": [...]} / {"volumes": [...]} object is the runner's failure,
// a 502, not a 200 carrying whatever it said.
func TestPortRegressionDiskUsageAndVolumeSizesOfAnotherShapeAre502(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	api := "/system/api/targets/" + s.lab + "/docker"
	for _, answer := range []string{"[]", `{"volumes":[]}`, `{"types":{}}`, ""} {
		sc.on("DISK_USAGE", "OK", answer)
		if st, obj, _ := s.call(s.alice, "GET", api+"/disk-usage", ""); st != 502 || obj["code"] != "DOCKER_FAILED" {
			t.Errorf("disk usage answered %q = %d %v, want 502 DOCKER_FAILED", answer, st, obj)
		}
	}
	for _, answer := range []string{"[]", `{"types":[]}`, `{"volumes":null}`, ""} {
		sc.on("VOLUME_SIZES", "OK", answer)
		if st, obj, _ := s.call(s.alice, "GET", api+"/volume-sizes", ""); st != 502 || obj["code"] != "DOCKER_FAILED" {
			t.Errorf("volume sizes answered %q = %d %v, want 502 DOCKER_FAILED", answer, st, obj)
		}
	}
	sc.on("DISK_USAGE", "OK", `{"types":[]}`)
	sc.on("VOLUME_SIZES", "OK", `{"volumes":[],"truncated":true}`)
	if st, obj, _ := s.call(s.alice, "GET", api+"/disk-usage", ""); st != 200 || plen(obj, "types") != 0 {
		t.Errorf("empty types = %d %v", st, obj)
	}
	if st, obj, _ := s.call(s.alice, "GET", api+"/volume-sizes", ""); st != 200 || obj["truncated"] != true {
		t.Errorf("volume sizes = %d %v", st, obj)
	}
}
