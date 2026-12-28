package server_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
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

// qits-4813: before the first workspace image a sign-in is refused in plain words, and no runner is
// asked; after the first release it starts.
func TestPortTargetSignInWaitsForAWorkspaceImage(t *testing.T) {
	s := connectedLab(t, func(c *config.Config) { c.Targets.ProbeImageFallback = "" })
	api := "/system/api/targets/" + s.lab + "/sign-ins"
	status, obj, _ := s.call(s.alice, "POST", api, `{"harness":"claude"}`)
	s.expect(status, 409, obj)
	if obj["code"] != "NO_WORKSPACE_IMAGE" || !strings.Contains(fmt.Sprint(obj["message"]), "no workspace image yet") {
		t.Errorf("refusal = %v", obj)
	}
	if err := s.env.Targets.OnSoftwareRelease(context.Background(), "qits/workspace", "2026.1223.2456", nil); err != nil {
		t.Fatalf("software release: %v", err)
	}
	status, obj, _ = s.call(s.alice, "POST", api, `{"harness":"claude"}`)
	s.expect(status, 202, obj)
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

	t.Run("health, a health check and a login check ask the connected runner", func(t *testing.T) {
		status, obj, _ := s.call(s.alice, "GET", "/system/api/targets/"+s.lab+"/health", "")
		s.expect(status, 200, obj)
		status, obj, _ = s.call(system, "POST", "/system/api/targets/"+s.lab+"/healthcheck", "")
		s.expect(status, 202, obj)
		if pstr(obj, "requestId") == "" {
			t.Errorf("healthcheck = %v", obj)
		}
		s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeHealthCheck })
		if st, body := s.rawCall(system, "POST", "/system/api/targets/"+s.lab+"/login-check", ""); st != 202 {
			t.Errorf("login-check = %d %s", st, body)
		}
		s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeProbeLogin })
		// A target with no runner can be asked nothing.
		for _, door := range []string{"/healthcheck", "/login-check"} {
			if st, obj, _ := s.call(system, "POST", "/system/api/targets/"+edge+door, ""); st != 409 || obj["code"] != "TARGET_UNAVAILABLE" {
				t.Errorf("%s on an unconnected target = %d %v", door, st, obj)
			}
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

// landingSignInID is how the landing page finds the running sign-in in a SIGN_IN_RUNNING message: its
// first match (SIGN_IN_ID and runningSignInId in qits-landing-app, src/app/core/system/sign-in.ts).
var landingSignInID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func TestPortTargetSignInDoors(t *testing.T) {
	s := connectedLab(t)
	api := "/system/api/targets/" + s.lab + "/sign-ins"
	progress := func(id, harness, state string, extra map[string]any) {
		t.Helper()
		frame := map[string]any{"type": protocol.TypeSignInProgress, "signInId": id, "harness": harness, "state": state}
		for k, v := range extra {
			frame[k] = v
		}
		if err := s.runner.Send(frame); err != nil {
			t.Fatalf("send progress: %v", err)
		}
	}
	awaitState := func(id, state string) map[string]any {
		t.Helper()
		var obj map[string]any
		eventually(t, "sign-in "+state, func() bool {
			_, obj, _ = s.call(s.alice, "GET", api+"/"+id, "")
			return obj["state"] == state
		})
		return obj
	}

	t.Run("only an administrator signs a target in, with a known harness", func(t *testing.T) {
		for _, who := range []string{"qits:system", "qits:agent", "qits:desk"} {
			if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "x", who), "POST", api, `{"harness":"claude"}`); st != 403 {
				t.Errorf("%s = %d, want 403", who, st)
			}
		}
		for _, body := range []string{`{"harness":"gemini"}`, `{}`, `{"harness":`} {
			if st, _, _ := s.call(s.alice, "POST", api, body); st != 400 {
				t.Errorf("%s = %d, want 400", body, st)
			}
		}
		if st, _, _ := s.call(s.alice, "POST", "/system/api/targets/"+ids.New().String()+"/sign-ins", `{"harness":"claude"}`); st != 404 {
			t.Errorf("unknown target = %d, want 404", st)
		}
	})

	t.Run("a claude sign-in runs on the runner and the code is relayed to it", func(t *testing.T) {
		status, started, _ := s.call(s.alice, "POST", api, `{"harness":" Claude "}`)
		s.expect(status, 202, started)
		checks(t, started, map[string]any{"harness": "claude", "state": "STARTING", "url": nil, "userCode": nil, "detail": nil})
		id := pstr(started, "signInId")
		sent := s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeSignIn })
		if sent.Raw["signInId"] != id || sent.Raw["harness"] != "claude" {
			t.Errorf("signIn frame = %v", sent.Raw)
		}
		// The target by its id and by its name: the message must lead the page to the sign-in.
		for _, target := range []string{s.lab, "lab"} {
			st, obj, _ := s.call(s.alice, "POST", "/system/api/targets/"+target+"/sign-ins", `{"harness":"claude"}`)
			if st != 409 || obj["code"] != "SIGN_IN_RUNNING" || landingSignInID.FindString(pstr(obj, "message")) != id {
				t.Errorf("a second start on %s = %d %v, want 409 SIGN_IN_RUNNING naming %s", target, st, obj, id)
			}
		}

		progress(id, "claude", "AWAITING_CODE", map[string]any{"url": "https://claude.ai/oauth"})
		checks(t, awaitState(id, "AWAITING_CODE"), map[string]any{"url": "https://claude.ai/oauth"})
		for _, body := range []string{`{"code":""}`, `{"code":"  "}`, `{"code":`} {
			if st, _, _ := s.call(s.alice, "POST", api+"/"+id+"/code", body); st != 400 {
				t.Errorf("code %s = %d, want 400", body, st)
			}
		}
		status, obj, _ := s.call(s.alice, "POST", api+"/"+id+"/code", `{"code":"the-browser-code#state"}`)
		s.expect(status, 202, obj)
		code := s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeSignInCode })
		if code.Raw["signInId"] != id || code.Raw["code"] != "the-browser-code#state" {
			t.Errorf("code frame = %v", code.Raw)
		}
		progress(id, "claude", "SUCCEEDED", nil)
		awaitState(id, "SUCCEEDED")
		if st, _, _ := s.call(s.alice, "POST", api+"/"+id+"/code", `{"code":"late"}`); st != 409 {
			t.Errorf("a code for a finished sign-in = %d, want 409", st)
		}
		status, obj, _ = s.call(s.alice, "POST", api, `{"harness":"kimi"}`)
		s.expect(status, 202, obj)
		status, obj, _ = s.call(s.alice, "POST", api, `{"harness":"agy"}`)
		s.expect(status, 202, obj)
	})

	t.Run("a cancel tells the runner and settles at once", func(t *testing.T) {
		s.env.SignIns.ResetInMemory()
		status, started, _ := s.call(s.alice, "POST", api, `{"harness":"kimi"}`)
		s.expect(status, 202, started)
		id := pstr(started, "signInId")
		progress(id, "kimi", "AWAITING_BROWSER", map[string]any{"url": "https://www.kimi.com/code", "userCode": "ABCD-1234"})
		checks(t, awaitState(id, "AWAITING_BROWSER"), map[string]any{"userCode": "ABCD-1234"})
		status, obj, _ := s.call(s.alice, "DELETE", api+"/"+id, "")
		s.expect(status, 202, obj)
		checks(t, obj, map[string]any{"state": "CANCELLED"})
		s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool {
			return e.Type == protocol.TypeSignInCancel && e.Raw["signInId"] == id
		})
		status, obj, _ = s.call(s.alice, "DELETE", api+"/"+id, "")
		s.expect(status, 202, obj)
		checks(t, obj, map[string]any{"state": "CANCELLED", "userCode": "ABCD-1234"})
		unknown := ids.New().String()
		for _, c := range []struct{ method, path, body string }{
			{"GET", api + "/" + unknown, ""}, {"DELETE", api + "/" + unknown, ""}, {"POST", api + "/" + unknown + "/code", `{"code":"c"}`},
		} {
			if st, _, _ := s.call(s.alice, c.method, c.path, c.body); st != 404 {
				t.Errorf("%s %s = %d, want 404", c.method, c.path, st)
			}
		}
	})

	t.Run("a sign-in the runner reports expired says so and frees the target at once", func(t *testing.T) {
		s.env.SignIns.ResetInMemory()
		status, started, _ := s.call(s.alice, "POST", api, `{"harness":"claude"}`)
		s.expect(status, 202, started)
		id := pstr(started, "signInId")
		progress(id, "claude", "EXPIRED", map[string]any{"detail": "nobody finished the sign-in in time"})
		checks(t, awaitState(id, "EXPIRED"), map[string]any{"detail": "nobody finished the sign-in in time"})
		if st, obj, _ := s.call(s.alice, "POST", api+"/"+id+"/code", `{"code":"late"}`); st != 409 {
			t.Errorf("a code for an expired sign-in = %d %v, want 409", st, obj)
		}
		status, next, _ := s.call(s.alice, "POST", api, `{"harness":"claude"}`)
		s.expect(status, 202, next)
		// A late cancel leaves the old one expired.
		status, obj, _ := s.call(s.alice, "DELETE", api+"/"+id, "")
		s.expect(status, 202, obj)
		checks(t, obj, map[string]any{"state": "EXPIRED"})
	})

	t.Run("a renewal needs a runner that can renew", func(t *testing.T) {
		s.env.SignIns.ResetInMemory()
		if st, _, _ := s.call(s.alice, "POST", api, `{"harness":"claude","renew":"yes"}`); st != 400 {
			t.Errorf("a renew that is no boolean = %d, want 400", st)
		}
		st, obj, _ := s.call(s.alice, "POST", api, `{"harness":"claude","renew":true}`)
		if st != 409 || obj["code"] != "RUNNER_CANNOT_RENEW" || !strings.Contains(pstr(obj, "message"), "upgraded") ||
			landingSignInID.MatchString(pstr(obj, "message")) {
			t.Fatalf("a renewal on an old runner = %d %v, want 409 RUNNER_CANNOT_RENEW naming no id", st, obj)
		}
		// Nothing was left behind: the same runner takes a plain sign-in at once, without renew.
		status, started, _ := s.call(s.alice, "POST", api, `{"harness":"claude","renew":false}`)
		s.expect(status, 202, started)
		sent := s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool {
			return e.Type == protocol.TypeSignIn && e.Raw["signInId"] == started["signInId"]
		})
		if _, has := sent.Raw["renew"]; has {
			t.Errorf("signIn frame = %v, want none with renew", sent.Raw)
		}

		s.env.SignIns.ResetInMemory()
		if err := s.runner.Send(map[string]any{
			"type": protocol.TypeHello, "runnerVersion": config.PinnedSystemRunnerVersion,
			"capabilityVersion": protocol.CapabilityVersion, "slots": 4, "heldLeases": []string{},
			"capabilities": map[string]any{"docker": true, "renewsSignIn": true},
		}); err != nil {
			t.Fatalf("hello: %v", err)
		}
		eventually(t, "the runner can renew", func() bool { return s.env.Registry.RenewsSignIn(s.lab) })
		status, started, _ = s.call(s.alice, "POST", api, `{"harness":"claude","renew":true}`)
		s.expect(status, 202, started)
		sent = s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool {
			return e.Type == protocol.TypeSignIn && e.Raw["signInId"] == started["signInId"]
		})
		if sent.Raw["renew"] != true {
			t.Errorf("signIn frame = %v, want renew", sent.Raw)
		}
	})

	t.Run("a runner that disconnects fails its sign-in", func(t *testing.T) {
		s.env.SignIns.ResetInMemory()
		status, started, _ := s.call(s.alice, "POST", api, `{"harness":"claude"}`)
		s.expect(status, 202, started)
		id := pstr(started, "signInId")
		s.runner.Close()
		obj := awaitState(id, "FAILED")
		if !strings.Contains(fmt.Sprint(obj["detail"]), "disconnected") {
			t.Errorf("detail = %v", obj["detail"])
		}
		eventually(t, "lab disconnected", func() bool { return !s.env.Registry.Connected(s.lab) })
		if st, obj, _ := s.call(s.alice, "POST", api, `{"harness":"claude"}`); st != 409 {
			t.Errorf("start on an unconnected target = %d %v, want 409", st, obj)
		}
	})
}
