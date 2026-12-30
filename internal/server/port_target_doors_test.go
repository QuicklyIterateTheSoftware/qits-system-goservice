package server_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// TargetDoorsTest: declaring, reading, changing, commissioning and removing a target over REST.
// The allocator's rules behind the doors are the targets package's; these pin the doors.

func TestPortTargetDeclareReadAndRoles(t *testing.T) {
	s := connectedLab(t)
	agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")

	t.Run("a create answers the target, its token and its install line once", func(t *testing.T) {
		status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge","description":"the edge","reservations":{"workspace":1}}`)
		s.expect(status, 201, body)
		checks(t, body, map[string]any{"target.name": "edge", "target.reservations.workspace": 1, "target.reservations.desk": 0})
		id := pstr(body, "target.id")
		if !strings.HasPrefix(pstr(body, "registrationToken"), "qits_tok_suite-") || !strings.Contains(pstr(body, "installLine"), "QITS_SYSTEM_RUNNER_ID='"+id+"'") {
			t.Errorf("create = %v", body)
		}
	})

	t.Run("a taken or malformed name is refused", func(t *testing.T) {
		if st, obj, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`); st != 409 || obj["code"] != "TARGET_NAME_TAKEN" {
			t.Errorf("taken = %d %v", st, obj)
		}
		for _, body := range []string{`{"name":"Not A Name"}`, `{"name":"neg","reservations":{"workspace":-1}}`, `{"name":`, `{}`} {
			if st, obj, _ := s.call(s.alice, "POST", "/system/api/targets", body); st != 400 {
				t.Errorf("%s = %d %v, want 400", body, st, obj)
			}
		}
	})

	t.Run("an agent reads targets and declares none", func(t *testing.T) {
		_, _, rows := s.call(agent, "GET", "/system/api/targets", "")
		names := map[string]bool{}
		for _, r := range rows {
			names[pstr(r, "name")] = true
		}
		if !names["lab"] || !names["edge"] {
			t.Errorf("targets = %v", names)
		}
		if st, _, _ := s.call(agent, "POST", "/system/api/targets", `{"name":"other"}`); st != 403 {
			t.Errorf("agent declare = %d, want 403", st)
		}
		if st, obj, _ := s.call(agent, "GET", "/system/api/targets/"+s.lab, ""); st != 200 || obj["name"] != "lab" {
			t.Errorf("read by id = %d %v", st, obj)
		}
		if st, _, _ := s.call(agent, "GET", "/system/api/targets/no-such-target", ""); st != 404 {
			t.Errorf("unknown target = %d, want 404", st)
		}
		for _, door := range []string{"/system/api/targets/usage", "/system/api/targets/warm-images", "/system/api/targets/" + s.lab + "/health", "/system/api/targets/lab/disk-history"} {
			if st, _, _ := s.call(agent, "GET", door, ""); st != 200 {
				t.Errorf("GET %s = %d, want 200", door, st)
			}
		}
	})

	t.Run("the capacity door needs a known slot type", func(t *testing.T) {
		status, obj, _ := s.call(agent, "GET", "/system/api/targets/capacity?slotType=workspace", "")
		s.expect(status, 200, obj)
		for _, q := range []string{"", "?slotType=", "?slotType=NOPE", "?slotType=DESK"} {
			if st, _, _ := s.call(agent, "GET", "/system/api/targets/capacity"+q, ""); st != 400 {
				t.Errorf("capacity%s = %d, want 400", q, st)
			}
		}
		if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "x", "qits:reader"), "GET", "/system/api/targets/capacity?slotType=RELEASE", ""); st != 403 {
			t.Errorf("a caller with no read role = %d, want 403", st)
		}
	})

	t.Run("the install script is text for an installer or an operator", func(t *testing.T) {
		installer := "Bearer " + s.env.Idp.MintSub(t, "tok-subject-1", "qits:target-runner-registration")
		for _, who := range []string{installer, s.alice} {
			status, hdr, text := portDo(t, s.env.URL, who, "GET", "/system/api/targets/install.sh", "")
			if status != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain") || !strings.HasPrefix(text, "#!") {
				t.Errorf("install.sh = %d %v %.40q", status, hdr, text)
			}
		}
		if st, _, _ := s.call(agent, "GET", "/system/api/targets/install.sh", ""); st != 403 {
			t.Errorf("agent install.sh = %d, want 403", st)
		}
	})
}

func TestPortTargetPatchDoor(t *testing.T) {
	s := connectedLab(t)
	path := "/system/api/targets/" + s.lab
	patch := func(body string, want int) map[string]any {
		t.Helper()
		status, obj, _ := s.call(s.alice, "PATCH", path, body)
		if status != want {
			t.Fatalf("PATCH %s = %d %v, want %d", body, status, obj, want)
		}
		return obj
	}

	obj := patch(`{"description":"four slots","reservations":{"workspace":1},"maximums":{"workspace":3,"desk":2,"nonsense":1}}`, 200)
	checks(t, obj, map[string]any{"description": "four slots", "reservations.workspace": 1, "maximums.workspace": 3, "maximums.desk": 2})

	// A member left out keeps its value; an explicit null clears one.
	obj = patch(`{"maximums":{"desk":null}}`, 200)
	checks(t, obj, map[string]any{"maximums.workspace": 3, "maximums.desk": nil})
	obj = patch(`{"description":null}`, 200)
	if obj["description"] != nil {
		t.Errorf("description after null = %v", obj["description"])
	}
	// A maximum below its reservation is a conflict.
	if _, o, _ := s.call(s.alice, "PATCH", path, `{"maximums":{"workspace":0}}`); o["code"] != "MAXIMUM_BELOW_RESERVATION" {
		t.Errorf("maximum below reservation = %v", o)
	}

	// A patch of nothing is refused.
	for _, body := range []string{`{}`, ``} {
		if o := patch(body, 400); !strings.Contains(fmt.Sprint(o), "Nothing to change") {
			t.Errorf("PATCH %q = %v", body, o)
		}
	}

	// The node's memory reserve: a docker size, bytes, or null for the default.
	obj = patch(`{"nodeMemoryReserve":"1g"}`, 200)
	obj = patch(`{"nodeMemoryReserveBytes":2147483648}`, 200)
	obj = patch(`{"nodeMemoryReserve":null}`, 200)
	obj = patch(`{"nodeMemoryReserve":"  "}`, 200)
	obj = patch(`{"nodeMemoryReserveBytes":null}`, 200)

	// The slots setting caps the total and null clears it.
	obj = patch(`{"slots":2}`, 200)
	obj = patch(`{"slots":null}`, 200)

	// The mirrors and the release memory.
	obj = patch(`{"gitMirror":true,"artifactsMirror":true,"imageMirror":true}`, 200)
	checks(t, obj, map[string]any{"gitMirror": true, "artifactsMirror": true, "imageMirror": true})
	obj = patch(`{"gitMirror":false,"artifactsMirror":false,"imageMirror":false,"releaseMemory":null}`, 200)
	checks(t, obj, map[string]any{"gitMirror": false, "artifactsMirror": false, "imageMirror": false})
	// A mirror flag that is not a boolean is ignored, as Java's Jackson binding left it.
	obj = patch(`{"gitMirror":"yes"}`, 200)
	patch(`{"releaseMemory":4096}`, 200)

	for _, bad := range []string{
		`[1]`,
		`{"description":5}`,
		`{"reservations":[1]}`,
		`{"maximums":[2]}`,
		`{"maximums":{"workspace":"two"}}`,
		`{"nodeMemoryReserve":5}`,
		`{"nodeMemoryReserve":"lots"}`,
		`{"nodeMemoryReserveBytes":"x"}`,
		`{"slots":"x"}`,
		`{"releaseMemory":"x"}`,
		`{"hostCleanup":5}`,
	} {
		patch(bad, 400)
	}
	if st, _, _ := s.call(s.alice, "PATCH", "/system/api/targets/"+ids.New().String(), `{"description":"x"}`); st != 404 {
		t.Errorf("patch of an unknown target = %d, want 404", st)
	}
	if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "x", "qits:agent"), "PATCH", path, `{"description":"x"}`); st != 403 {
		t.Errorf("qits:agent patch = %d, want 403", st)
	}
}

// The bootstrap holds qits:system and nothing else, and no person is there yet (qits-4832).
func TestTheBootstrapSetsUpTheFirstTarget(t *testing.T) {
	s := connectedLab(t)
	bootstrap := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-bootstrap", "qits:system")
	status, created, _ := s.call(bootstrap, "POST", "/system/api/targets", `{"name":"first"}`)
	s.expect(status, 201, created)
	first := "/system/api/targets/" + pstr(created, "target.id")
	for _, c := range [][3]string{
		{"PATCH", first, `{"releaseMemory":10240}`},
		{"POST", first + "/registration-token", ""},
		{"POST", "/system/api/targets/" + s.lab + "/greenlight", ""},
	} {
		status, obj, _ := s.call(bootstrap, c[0], c[1], c[2])
		s.expect(status, 200, obj)
	}
	agent := "Bearer " + s.env.Idp.MintSub(t, "an-agent", "qits:agent")
	for _, c := range [][3]string{
		{"POST", "/system/api/targets", `{"name":"second"}`},
		{"PATCH", first, `{"releaseMemory":10240}`},
		{"POST", first + "/registration-token", ""},
		{"POST", first + "/greenlight", ""},
	} {
		if st, _, _ := s.call(agent, c[0], c[1], c[2]); st != 403 {
			t.Errorf("qits:agent %s %s = %d, want 403", c[0], c[1], st)
		}
	}
	if st, _, _ := s.call(bootstrap, "DELETE", first, ""); st != 403 {
		t.Errorf("qits:system delete = %d, want 403", st)
	}
}

func TestPortTargetCommissioningDoors(t *testing.T) {
	s := connectedLab(t)
	status, created, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`)
	s.expect(status, 201, created)
	edge := pstr(created, "target.id")
	system := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-network-access", "qits:system")

	t.Run("a rotation with no body answers a new line; slots are carried", func(t *testing.T) {
		status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+edge+"/registration-token", "")
		s.expect(status, 200, obj)
		if pstr(obj, "registrationToken") == "" || pstr(obj, "installLine") == "" {
			t.Errorf("rotation = %v", obj)
		}
		status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/"+edge+"/registration-token", `{"slots":3}`)
		s.expect(status, 200, obj)
		if !strings.Contains(pstr(obj, "installLine"), "QITS_SYSTEM_RUNNER_SLOTS='3'") {
			t.Errorf("line = %s", pstr(obj, "installLine"))
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+edge+"/registration-token", `{"slots":`); st != 400 {
			t.Errorf("bad body = %d", st)
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/registration-token", ""); st != 404 {
			t.Errorf("unknown target = %d", st)
		}
	})

	var subject string
	if err := s.env.Pool.QueryRow(t.Context(), `select registration_token_subject from target where id = $1`, edge).Scan(&subject); err != nil {
		t.Fatal(err)
	}

	t.Run("the registration check confirms the live token's subject and is qits:system's", func(t *testing.T) {
		status, obj, _ := s.call(system, "POST", "/system/api/targets/"+edge+"/registration-check", `{"subject":"`+subject+`"}`)
		s.expect(status, 200, obj)
		checks(t, obj, map[string]any{"targetId": edge, "targetName": "edge"})
		if st, _, _ := s.call(system, "POST", "/system/api/targets/"+edge+"/registration-check", `{"subject":"someone-else"}`); st != 403 {
			t.Errorf("a different subject = %d, want 403", st)
		}
		if st, _, _ := s.call(system, "POST", "/system/api/targets/"+s.lab+"/registration-check", `{"subject":"`+subject+`"}`); st != 403 {
			t.Errorf("no live token = %d, want 403", st)
		}
		if st, _, _ := s.call(system, "POST", "/system/api/targets/"+edge+"/registration-check", `nope`); st != 400 {
			t.Errorf("bad body = %d, want 400", st)
		}
		agent := "Bearer " + s.env.Idp.MintSub(t, "x", "qits:agent")
		if st, _, _ := s.call(agent, "POST", "/system/api/targets/"+edge+"/registration-check", `{"subject":"`+subject+`"}`); st != 403 {
			t.Errorf("agent = %d, want 403", st)
		}
	})

	t.Run("a runner registers once with its own token", func(t *testing.T) {
		installer := "Bearer " + s.env.Idp.MintSub(t, subject, "qits:target-runner-registration")
		other := "Bearer " + s.env.Idp.MintSub(t, "tok-subject-999", "qits:target-runner-registration")
		if st, _, _ := s.call(other, "POST", "/system/api/targets/"+edge+"/register", `{}`); st != 403 {
			t.Errorf("another token = %d, want 403", st)
		}
		if st, _, _ := s.call(installer, "POST", "/system/api/targets/"+edge+"/register", `{"capabilities":`); st != 400 {
			t.Errorf("bad body = %d, want 400", st)
		}
		status, obj, _ := s.call(installer, "POST", "/system/api/targets/"+edge+"/register", `{"capabilities":{"docker":true,"arch":"amd64"}}`)
		s.expect(status, 200, obj)
		if pstr(obj, "clientId") == "" {
			t.Errorf("registered = %v", obj)
		}
		if st, obj, _ := s.call(installer, "POST", "/system/api/targets/"+edge+"/register", `{}`); st < 400 {
			t.Errorf("a second registration = %d %v, want refused", st, obj)
		}
	})

	t.Run("a greenlight lifts the quarantine for an operator", func(t *testing.T) {
		s.sql(`update target set quarantined_at = now(), quarantine_reason = 'test' where id = $1`, s.lab)
		status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/greenlight", "")
		s.expect(status, 200, obj)
		if obj["quarantined"] != false {
			t.Errorf("greenlit = %v", obj)
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/greenlight", ""); st != 404 {
			t.Errorf("unknown = %d, want 404", st)
		}
	})

	t.Run("health and a health check ask the connected runner", func(t *testing.T) {
		status, obj, _ := s.call(s.alice, "GET", "/system/api/targets/"+s.lab+"/health", "")
		s.expect(status, 200, obj)
		status, obj, _ = s.call(system, "POST", "/system/api/targets/"+s.lab+"/healthcheck", "")
		s.expect(status, 202, obj)
		if pstr(obj, "requestId") == "" {
			t.Errorf("healthcheck = %v", obj)
		}
		s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeHealthCheck })
		// A target with no runner can be asked nothing.
		if st, obj, _ := s.call(system, "POST", "/system/api/targets/"+edge+"/healthcheck", ""); st != 409 || obj["code"] != "TARGET_UNAVAILABLE" {
			t.Errorf("/healthcheck on an unconnected target = %d %v", st, obj)
		}
		if st, _, _ := s.call(s.alice, "GET", "/system/api/targets/"+ids.New().String()+"/health", ""); st != 404 {
			t.Errorf("unknown health = %d", st)
		}
	})

	t.Run("the node mirror reset and the slot recalculation", func(t *testing.T) {
		for _, mirror := range []string{"git", "artifacts", "images"} {
			status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/node-mirror/reset", `{"mirror":"`+mirror+`"}`)
			s.expect(status, 202, obj)
		}
		status, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/node-mirror/reset", `{"mirror":"svn"}`)
		if status != 400 || obj["code"] != "UNKNOWN_MIRROR" {
			t.Errorf("unknown mirror = %d %v", status, obj)
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/node-mirror/reset", `{"mirror":`); st != 400 {
			t.Errorf("bad body = %d", st)
		}
		status, obj, _ = s.call(s.alice, "POST", "/system/api/targets/"+s.lab+"/slots/recalculate", "")
		s.expect(status, 200, obj)
		if obj["id"] != s.lab {
			t.Errorf("recalculated = %v", obj)
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/slots/recalculate", ""); st != 404 {
			t.Errorf("unknown recalculate = %d", st)
		}
	})

	t.Run("a target holding a live lease cannot be deleted; an idle one can", func(t *testing.T) {
		s.runningOnLab("busy")
		if st, obj, _ := s.call(s.alice, "DELETE", "/system/api/targets/"+s.lab, ""); st != 409 {
			t.Errorf("busy delete = %d %v, want 409", st, obj)
		}
		if st, _, _ := s.call(s.alice, "DELETE", "/system/api/targets/"+edge, ""); st != 204 {
			t.Errorf("idle delete = %d, want 204", st)
		}
		if st, _, _ := s.call(s.alice, "DELETE", "/system/api/targets/"+edge, ""); st != 404 {
			t.Errorf("delete again = %d, want 404", st)
		}
	})
}
