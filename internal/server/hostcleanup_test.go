package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// HostCleanupTest (qits-4262): a target's host cleanup doors relay their request to the target's
// runner as a docker frame's gc and answer its report without its targetId; the target's hostCleanup scope is
// stored, shown, set by PATCH and sent in every Estate.

const hcImagesReport = `{"dryRun":true,"examined":3,"bytesReclaimed":0,"removed":[],"kept":[{"id":"sha256:1","tags":["x:1"],"reason":"OUT_OF_SCOPE"}],"failed":[],"scope":"OWN","targetId":"t"}`

// gcRunner answers every docker frame with answer and keeps the frames it was sent.
type gcRunner struct {
	mu     sync.Mutex
	frames []map[string]any
}

func (g *gcRunner) install(s *maintenanceSuite, answer func(req map[string]any) map[string]any) {
	s.runner.OnDocker(func(req map[string]any) map[string]any {
		g.mu.Lock()
		g.frames = append(g.frames, req)
		g.mu.Unlock()
		return answer(req)
	})
}

func (g *gcRunner) sent() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.frames...)
}

func dockerResult(req map[string]any, status, body string) map[string]any {
	return map[string]any{"type": protocol.TypeDockerResult, "requestId": req["requestId"], "status": status, "body": body, "truncated": false}
}

// rawCall answers status and the body as sent.
func (s *maintenanceSuite) rawCall(bearer, method, path, body string) (int, string) {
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
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func gcOf(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	text, ok := frame["gc"].(string)
	if !ok {
		t.Fatalf("frame gc = %#v, want a JSON string", frame["gc"])
	}
	var gc map[string]any
	if err := json.Unmarshal([]byte(text), &gc); err != nil {
		t.Fatalf("frame gc %q is not JSON: %v", text, err)
	}
	return gc
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// checkReport says whether body is the runner's report without the target's id.
func checkReport(t *testing.T, body, report string) {
	t.Helper()
	var got, want map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("body = %s: %v", body, err)
	}
	if err := json.Unmarshal([]byte(report), &want); err != nil {
		t.Fatal(err)
	}
	delete(want, "targetId")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %s, want the runner's report %s without targetId", body, report)
	}
}

func TestHostCleanupImagesRelaysTheRequestAndAnswersTheReport(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", hcImagesReport) })

	// By name, as the CLI's --target names it.
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/docker/gc/images",
		`{"dryRun":false,"minAge":"PT2H","keep":["registry/a:1"],"keepPrefixes":["registry/qits/"]}`)
	if status != 200 {
		t.Fatalf("status = %d, want 200; body = %s", status, body)
	}
	checkReport(t, body, hcImagesReport)
	frames := g.sent()
	if len(frames) != 1 {
		t.Fatalf("runner got %d docker frames, want 1", len(frames))
	}
	if frames[0]["op"] != "GC_IMAGES" || frames[0]["name"] != nil {
		t.Errorf("frame op/name = %v/%v, want GC_IMAGES/null", frames[0]["op"], frames[0]["name"])
	}
	got := asJSON(gcOf(t, frames[0]))
	want := `{"dryRun":false,"keep":["registry/a:1"],"keepPrefixes":["registry/qits/"],"minAge":"PT2H"}`
	if got != want {
		t.Errorf("gc = %s, want %s", got, want)
	}

	rows := s.audit("DOCKER_GC_IMAGES")
	if len(rows) != 1 || rows[0].outcome != "OK" || !strings.Contains(rows[0].args, `"dryRun": false`) {
		t.Errorf("audit = %+v, want one OK row carrying the request", rows)
	}
}

// qits-4367: the runner's paced image run keeps a large image BUSY under an image build and the
// candidates it never reached NOT_ATTEMPTED, and says in stopped why it stopped. The door decodes
// none of it: every member but targetId reaches the caller as the runner wrote it.
func TestHostCleanupImagesRelaysBusyNotAttemptedAndStopped(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	report := `{"scope":"NODE","targetId":"t","dryRun":false,"examined":3,"bytesReclaimed":5000000,` +
		`"removed":[{"id":"sha256:9","tags":[],"sizeBytes":5000000,"reason":"DANGLING"}],` +
		`"kept":[{"id":"sha256:8","tags":[],"sizeBytes":13400000000,"reason":"BUSY"},` +
		`{"id":"sha256:7","tags":["old/thing:a"],"sizeBytes":6000000,"reason":"NOT_ATTEMPTED"}],` +
		`"failed":[],"stopped":"docker version did not answer within 10s"}`
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", report) })

	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/images", `{"dryRun":false}`)
	if status != 200 {
		t.Fatalf("status = %d, want 200; body = %s", status, body)
	}
	checkReport(t, body, report)
}

func TestHostCleanupRefusesAReportThatIsNoJSONObject(t *testing.T) {
	s := connectedLab(t)
	for _, report := range []string{"", "no json", "null", "[]", `"t"`} {
		g := &gcRunner{}
		g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", report) })
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/images", "")
		if status != 502 || !strings.Contains(body, "with no JSON report") {
			t.Errorf("report %q: status = %d, want 502; body = %s", report, status, body)
		}
	}
}

func TestHostCleanupDefaultsToADryRun(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"dryRun":true}`) })

	for _, c := range []struct{ path, body, op, gc string }{
		{"images", "", "GC_IMAGES", `{"dryRun":true,"keep":[],"keepPrefixes":[],"minAge":null}`},
		{"images", `{"minAge":"PT1H"}`, "GC_IMAGES", `{"dryRun":true,"keep":[],"keepPrefixes":[],"minAge":"PT1H"}`},
		{"build-cache", `{"dryRun":null}`, "GC_BUILD_CACHE", `{"builderKeepStorageBytes":null,"dryRun":true,"keepStorageBytes":null}`},
		{"build-cache", `{"dryRun":false,"keepStorageBytes":10737418240,"builderKeepStorageBytes":5368709120}`, "GC_BUILD_CACHE",
			`{"builderKeepStorageBytes":5368709120,"dryRun":false,"keepStorageBytes":10737418240}`},
		{"build-cache", `{"dryRun":false,"keepImages":["golang:1.27","qits/workspace:1"]}`, "GC_BUILD_CACHE",
			`{"builderKeepStorageBytes":null,"dryRun":false,"keepImages":["golang:1.27","qits/workspace:1"],"keepStorageBytes":null}`},
	} {
		before := len(g.sent())
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/"+c.path, c.body)
		if status != 200 {
			t.Fatalf("%s %s: status = %d, want 200; body = %s", c.path, c.body, status, body)
		}
		frames := g.sent()
		if len(frames) != before+1 {
			t.Fatalf("%s: runner got %d new frames, want 1", c.path, len(frames)-before)
		}
		f := frames[len(frames)-1]
		if f["op"] != c.op {
			t.Errorf("%s: op = %v, want %s", c.path, f["op"], c.op)
		}
		if got := asJSON(gcOf(t, f)); got != c.gc {
			t.Errorf("%s %s: gc = %s, want %s", c.path, c.body, got, c.gc)
		}
	}
}

// qits-5496: no clean-up of volumes can be asked for, and the runner hears nothing of the attempt.
func TestHostCleanupHasNoDoorForVolumes(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{}`) })
	if status, body := s.rawCall(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/volumes", `{"dryRun":false}`); status != 404 {
		t.Errorf("status = %d, want 404; body = %s", status, body)
	}
	if n := len(g.sent()); n != 0 {
		t.Errorf("runner got %d frames, want 0", n)
	}
}

func TestHostCleanupRefusesAMalformedBodyWithoutAskingTheRunner(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{}`) })

	for _, c := range []struct{ path, body string }{
		{"images", `{"minAge":"2h"}`},
		{"images", `{"minAge":"PT"}`},
		{"images", `{"minAge":"P1Y"}`},
		{"images", `{"minAge":"-PT1H"}`},
		{"images", `{"keep":"registry/a:1"}`},
		{"images", `{"minAge":"yesterday"}`},
		{"images", `{"dryRun":"yes"}`},
		{"build-cache", `{"keepStorageBytes":-1}`},
		{"build-cache", `not json`},
	} {
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/"+c.path, c.body)
		if status != 400 {
			t.Errorf("%s %s: status = %d, want 400; body = %s", c.path, c.body, status, body)
		}
	}
	if n := len(g.sent()); n != 0 {
		t.Errorf("runner got %d frames for malformed requests, want 0", n)
	}
}

func TestHostCleanupMapsTheRunnersAnswer(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	answer := map[string]map[string]any{}
	g.install(s, func(req map[string]any) map[string]any {
		a := answer["next"]
		a["requestId"] = req["requestId"]
		return a
	})

	answer["next"] = map[string]any{"type": protocol.TypeDockerResult, "status": "FAILED", "body": "docker image prune: permission denied"}
	status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/images", `{"dryRun":true}`)
	if status != 502 || !strings.Contains(obj["message"].(string), "permission denied") {
		t.Errorf("FAILED: status = %d body = %v, want 502 carrying the runner's detail", status, obj)
	}

	answer["next"] = map[string]any{"type": protocol.TypeDockerResult, "status": "REFUSED", "body": "unknown op: GC_BUILD_CACHE"}
	status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/build-cache", `{"dryRun":true}`)
	if status != 409 || obj["message"] != "the runner on lab is too old for host cleanup" {
		t.Errorf("REFUSED: status = %d body = %v, want 409 the runner on lab is too old for host cleanup", status, obj)
	}

	answer["next"] = map[string]any{"type": protocol.TypeDockerResult, "status": "OK", "body": "not json"}
	status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/docker/gc/build-cache", `{"dryRun":true}`)
	if status != 502 {
		t.Errorf("OK without a JSON report: status = %d body = %v, want 502", status, obj)
	}

	if rows := s.audit("DOCKER_GC_IMAGES"); len(rows) != 1 || rows[0].outcome != "FAILED" {
		t.Errorf("audit of the failed run = %+v, want one FAILED row", rows)
	}
}

func TestHostCleanupAnUnknownOrUnconnectedTarget(t *testing.T) {
	s := connectedLab(t)
	status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/docker/gc/images", `{"dryRun":true}`)
	if status != 404 {
		t.Errorf("unknown target: status = %d body = %v, want 404", status, obj)
	}
	status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/no-such-target/docker/gc/build-cache", `{}`)
	if status != 404 {
		t.Errorf("unknown target name: status = %d body = %v, want 404", status, obj)
	}

	idle := ids.New().String()
	s.sql(`insert into target (id, name, slots_total, created_at) values ($1, 'idle', 2, $2)`, idle, time.Now().UTC())
	status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/"+idle+"/docker/gc/build-cache", `{"dryRun":true}`)
	if status != 409 || obj["code"] != "TARGET_OFFLINE" {
		t.Errorf("unconnected target: status = %d body = %v, want 409 TARGET_OFFLINE", status, obj)
	}
}

func TestHostCleanupAdmitsTheOrchestratorsCredential(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"dryRun":true}`) })

	orchestrator := "Bearer qits_tok_hostcleanup-qits-orchestrator"
	s.env.Idp.GrantBearer(orchestrator, "dev-qits-orchestrator-goservice", "qits:system")
	if status, body := s.rawCall(orchestrator, "POST", "/system/api/targets/"+s.lab+"/docker/gc/images", `{"dryRun":true}`); status != 200 {
		t.Errorf("qits:system: status = %d, want 200; body = %s", status, body)
	}
	agent := "Bearer " + s.env.Idp.MintSub(t, "an-agent", "qits:agent")
	if status, body := s.rawCall(agent, "POST", "/system/api/targets/"+s.lab+"/docker/gc/images", `{"dryRun":true}`); status != 403 {
		t.Errorf("qits:agent: status = %d, want 403; body = %s", status, body)
	}
	// qits-4263: the gc's "Disk usage before/after" steps read each target's disk use too.
	if status, body := s.rawCall(orchestrator, "GET", "/system/api/targets/"+s.lab+"/docker/disk-usage", ""); status == 401 || status == 403 {
		t.Errorf("qits:system on disk-usage: status = %d, want admitted; body = %s", status, body)
	}
	if status, body := s.rawCall(agent, "GET", "/system/api/targets/"+s.lab+"/docker/disk-usage", ""); status != 403 {
		t.Errorf("qits:agent on disk-usage: status = %d, want 403; body = %s", status, body)
	}
}

func TestHostCleanupScopeIsStoredShownAndSentInTheEstate(t *testing.T) {
	s := connectedLab(t)
	path := "/system/api/targets/" + s.lab

	status, obj, _ := s.call(s.alice, "GET", path, "")
	s.expect(status, 200, obj)
	s.want(obj, "hostCleanup", "OWN")

	status, obj, _ = s.call(s.alice, "PATCH", path, `{"hostCleanup":"NODE"}`)
	s.expect(status, 200, obj)
	s.want(obj, "hostCleanup", "NODE")
	estate := s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeEstate })
	if estate.Raw["hostCleanup"] != "NODE" {
		t.Errorf("estate after the change: hostCleanup = %v, want NODE", estate.Raw["hostCleanup"])
	}

	// Every later estate carries it too.
	frame, err := s.env.Targets.EstateOf(context.Background(), s.lab)
	if err != nil {
		t.Fatalf("estate: %v", err)
	}
	if frame["hostCleanup"] != "NODE" {
		t.Errorf("EstateOf hostCleanup = %v, want NODE", frame["hostCleanup"])
	}

	// Absent or null leaves it; another patch does not move it.
	status, obj, _ = s.call(s.alice, "PATCH", path, `{"description":"the lab","hostCleanup":null}`)
	s.expect(status, 200, obj)
	s.want(obj, "hostCleanup", "NODE")

	for _, bad := range []string{`{"hostCleanup":"ALL"}`, `{"hostCleanup":""}`, `{"hostCleanup":true}`} {
		status, obj, _ = s.call(s.alice, "PATCH", path, bad)
		if status != 400 {
			t.Errorf("PATCH %s: status = %d body = %v, want 400", bad, status, obj)
		}
	}

	status, obj, _ = s.call(s.alice, "PATCH", path, `{"hostCleanup":"own"}`)
	s.expect(status, 200, obj)
	s.want(obj, "hostCleanup", "OWN")
	var stored string
	if err := s.env.Pool.QueryRow(context.Background(), `select host_cleanup from target where id = $1`, s.lab).Scan(&stored); err != nil {
		t.Fatalf("read host_cleanup: %v", err)
	}
	if stored != "OWN" {
		t.Errorf("stored host_cleanup = %q, want OWN", stored)
	}
	estate = s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool {
		return e.Type == protocol.TypeEstate && e.Raw["hostCleanup"] == "OWN"
	})

	// The column refuses anything else.
	if _, err := s.env.Pool.Exec(context.Background(), `update target set host_cleanup = 'ALL' where id = $1`, s.lab); err == nil {
		t.Errorf("host_cleanup took 'ALL', want the check constraint to refuse it")
	}
}

// A target is renamed by its old name, and is found by the new one only (qits-4999).
func TestRenameTargetThroughTheDoor(t *testing.T) {
	s := connectedLab(t)
	status, obj, _ := s.call(s.alice, "PATCH", "/system/api/targets/lab", `{"name":"build-box"}`)
	s.expect(status, 200, obj)
	s.want(obj, "name", "build-box")
	s.want(obj, "id", s.lab)
	if status, obj, _ = s.call(s.alice, "GET", "/system/api/targets/lab", ""); status != 404 {
		t.Errorf("the old name = %d %v, want 404", status, obj)
	}
	status, obj, _ = s.call(s.alice, "GET", "/system/api/targets/build-box", "")
	s.expect(status, 200, obj)
	s.want(obj, "id", s.lab)

	// Null leaves it, as absent does.
	status, obj, _ = s.call(s.alice, "PATCH", "/system/api/targets/build-box", `{"name":null}`)
	s.expect(status, 200, obj)
	s.want(obj, "name", "build-box")
	for _, bad := range []string{`{"name":7}`, `{"name":""}`, `{"name":"usage"}`} {
		if status, obj, _ = s.call(s.alice, "PATCH", "/system/api/targets/build-box", bad); status != 400 {
			t.Errorf("PATCH %s = %d %v, want 400", bad, status, obj)
		}
	}
}
