package server_test

import (
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// PUT and DELETE /system/api/targets/{id}/runner-image (qits-4294): an operator pins one target's
// runner to its own image and clears it again; the target's view shows both the image and the
// effective pin.

func TestRunnerImageDoors(t *testing.T) {
	s := connectedLab(t)
	path := "/system/api/targets/" + s.lab + "/runner-image"
	own := "registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1223.7"
	svc := "registry.qits.wohlben.eu/qits/qits-system-runner-go:" + config.PinnedSystemRunnerVersion

	t.Run("a target without its own image reads the service pin", func(t *testing.T) {
		status, body, _ := s.call(s.alice, "GET", "/system/api/targets/"+s.lab, "")
		s.expect(status, 200, body)
		if v, present := body["runnerImage"]; !present || v != nil {
			t.Errorf("runnerImage = %v (present %v), want null", v, present)
		}
		checks(t, body, map[string]any{"runnerPin.source": "SERVICE", "runnerPin.image": svc, "runnerPin.version": config.PinnedSystemRunnerVersion})
	})

	t.Run("only an operator sets or clears it", func(t *testing.T) {
		for _, roles := range [][]string{{"qits:agent"}, {"qits:system"}, {"qits:desk"}, {"qits:target-runner"}} {
			bearer := "Bearer " + s.env.Idp.MintSub(t, "someone", roles...)
			if st, _, _ := s.call(bearer, "PUT", path, `{"runnerImage":"`+own+`"}`); st != 403 {
				t.Errorf("%v PUT = %d, want 403", roles, st)
			}
			if st, _, _ := s.call(bearer, "DELETE", path, ""); st != 403 {
				t.Errorf("%v DELETE = %d, want 403", roles, st)
			}
		}
	})

	t.Run("anything but a tag of the runner repository is refused", func(t *testing.T) {
		for _, body := range []string{
			`{}`, `{"runnerImage":null}`, `{"runnerImage":""}`, `{"runnerImage":42}`, `{"runnerImage":`,
			`{"runnerImage":"registry.qits.wohlben.eu/qits/workspace:2026.1"}`,
			`{"runnerImage":"ghcr.io/someone/qits-system-runner:2026.1"}`,
			`{"runnerImage":"registry.qits.wohlben.eu/qits/qits-system-runner"}`,
			// The archived Java runner's repository (qits-4294).
			`{"runnerImage":"registry.qits.wohlben.eu/qits/qits-system-runner:2026.1223.7"}`,
			`{"runnerImage":"registry.qits.wohlben.eu/qits/qits-system-runner-gox:2026.1"}`,
			`{"runnerImage":"registry.qits.wohlben.eu/qits/other:2026.1"}`,
			`{"runnerImage":"registry.qits.wohlben.eu/qits/qits-system-runner-go"}`,
		} {
			if st, obj, _ := s.call(s.alice, "PUT", path, body); st != 400 {
				t.Errorf("%s = %d %v, want 400", body, st, obj)
			}
		}
		if st, _, _ := s.call(s.alice, "PUT", "/system/api/targets/00000000-0000-4000-8000-000000000999/runner-image", `{"runnerImage":"`+own+`"}`); st != 404 {
			t.Errorf("unknown target = %d, want 404", st)
		}
	})

	t.Run("a set pins the target and tells its runner to upgrade", func(t *testing.T) {
		status, body, _ := s.call(s.alice, "PUT", path, `{"runnerImage":"`+own+`"}`)
		s.expect(status, 200, body)
		checks(t, body, map[string]any{"runnerImage": own, "runnerPin.source": "TARGET", "runnerPin.image": own,
			"runnerPin.version": "2026.1223.7", "connectionState": "UPGRADING", "upgradingTo": "2026.1223.7"})
		up := s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeUpgrade })
		if up.Raw["version"] != "2026.1223.7" || up.Raw["image"] != own {
			t.Errorf("upgrade = %v", up.Raw)
		}
	})

	t.Run("a clear rolls it back to the service pin", func(t *testing.T) {
		status, body, _ := s.call(s.alice, "DELETE", path, "")
		s.expect(status, 200, body)
		if body["runnerImage"] != nil {
			t.Errorf("runnerImage = %v after the clear", body["runnerImage"])
		}
		checks(t, body, map[string]any{"runnerPin.source": "SERVICE", "runnerPin.image": svc, "connectionState": "CONNECTED"})
	})

	t.Run("every change is audited with who", func(t *testing.T) {
		status, _, rows := s.call(s.alice, "GET", "/system/api/targets/"+s.lab+"/docker/audit", "")
		s.expect(status, 200, nil)
		ops := map[string]string{}
		for _, row := range rows {
			if op := pstr(row, "operation"); op == "RUNNER_IMAGE_SET" || op == "RUNNER_IMAGE_CLEAR" {
				ops[op] = pstr(row, "actor") + " " + pstr(row, "outcome")
			}
		}
		if ops["RUNNER_IMAGE_SET"] != "alice SET" || ops["RUNNER_IMAGE_CLEAR"] != "alice CLEARED" {
			t.Errorf("audit = %v", ops)
		}
	})

	t.Run("a target may be pinned to the Go runner's own repository", func(t *testing.T) {
		goImage := "registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1224.1"
		status, body, _ := s.call(s.alice, "PUT", path, `{"runnerImage":"`+goImage+`"}`)
		s.expect(status, 200, body)
		checks(t, body, map[string]any{"runnerImage": goImage, "runnerPin.source": "TARGET", "runnerPin.image": goImage,
			"runnerPin.version": "2026.1224.1"})
		if status, _, _ := s.call(s.alice, "DELETE", path, ""); status != 200 {
			t.Errorf("clear = %d", status)
		}
	})
}

// qits-4786: a runner image is pinned only to a tag qits-artifacts holds. A tag it does not hold is
// 422 and one nobody could check is 503; either way nothing is stored and no runner is told.
func TestRunnerImageMustBeInTheRegistry(t *testing.T) {
	s := connectedLab(t)
	path := "/system/api/targets/" + s.lab + "/runner-image"
	const tag = "2026.1222.191349"
	goImage := "registry.qits.wohlben.eu/qits/qits-system-runner-go:" + tag

	unpinned := func(t *testing.T) {
		t.Helper()
		status, body, _ := s.call(s.alice, "GET", "/system/api/targets/"+s.lab, "")
		s.expect(status, 200, body)
		if body["runnerImage"] != nil {
			t.Errorf("runnerImage = %v, want nothing stored", body["runnerImage"])
		}
		checks(t, body, map[string]any{"runnerPin.source": "SERVICE", "connectionState": "CONNECTED"})
		_, _, rows := s.call(s.alice, "GET", "/system/api/targets/"+s.lab+"/docker/audit", "")
		for _, row := range rows {
			if pstr(row, "operation") == "RUNNER_IMAGE_SET" {
				t.Errorf("a refused set is audited as set: %v", row)
			}
		}
	}

	t.Run("a tag the registry does not hold is 422", func(t *testing.T) {
		s.env.Artifacts.Missing("qits/qits-system-runner-go", tag)
		t.Cleanup(s.env.Artifacts.Reset)
		status, body, _ := s.call(s.alice, "PUT", path, `{"runnerImage":"`+goImage+`"}`)
		s.expect(status, 422, body)
		want := goImage + " is not in the registry: qits-artifacts has no tag " + tag + " of qits/qits-system-runner-go"
		if body["message"] != want || body["code"] != "RUNNER_IMAGE_NOT_IN_REGISTRY" {
			t.Errorf("refusal = %v, want %q", body, want)
		}
		unpinned(t)
	})

	t.Run("an unreachable qits-artifacts is 503", func(t *testing.T) {
		s.env.Artifacts.SetDown(true)
		t.Cleanup(s.env.Artifacts.Reset)
		status, body, _ := s.call(s.alice, "PUT", path, `{"runnerImage":"`+goImage+`"}`)
		s.expect(status, 503, body)
		if body["code"] != "REGISTRY_UNAVAILABLE" || !strings.Contains(pstr(body, "message"), "the registry could not be checked") {
			t.Errorf("refusal = %v", body)
		}
		unpinned(t)
	})

	t.Run("a tag the registry holds is pinned", func(t *testing.T) {
		status, body, _ := s.call(s.alice, "PUT", path, `{"runnerImage":"`+goImage+`"}`)
		s.expect(status, 200, body)
		checks(t, body, map[string]any{"runnerImage": goImage, "runnerPin.source": "TARGET", "runnerPin.version": tag})
		if asked := s.env.Artifacts.Asked(); len(asked) != 1 || asked[0] != "qits/qits-system-runner-go:"+tag {
			t.Errorf("asked qits-artifacts about %v", asked)
		}
	})

	t.Run("a clear asks nothing", func(t *testing.T) {
		s.env.Artifacts.SetDown(true)
		t.Cleanup(s.env.Artifacts.Reset)
		status, body, _ := s.call(s.alice, "DELETE", path, "")
		s.expect(status, 200, body)
		if body["runnerImage"] != nil {
			t.Errorf("runnerImage = %v after the clear", body["runnerImage"])
		}
	})
}

// GET /system/api/pins (qits-4786): the runner image tags the registry gc keeps, readable by
// qits:system, which qits-orchestrator calls with.
func TestRunnerImagePinsDoor(t *testing.T) {
	s := connectedLab(t)
	s.sql(`update target set runner_image='registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1222.191349', runner_version='2026.1222.100000' where id=$1`, s.lab)
	bearer := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-orchestrator", "qits:system")
	status, body, _ := s.call(bearer, "GET", "/system/api/pins", "")
	s.expect(status, 200, body)
	pins, _ := body["pins"].([]any)
	seen := map[string]bool{}
	for _, raw := range pins {
		p, _ := raw.(map[string]any)
		ts, _ := p["targets"].([]any)
		for _, rt := range ts {
			tt, _ := rt.(map[string]any)
			seen[pstr(p, "image")+":"+pstr(p, "version")+" "+pstr(tt, "name")+" "+pstr(tt, "reason")] = true
		}
		if p["service"] == true {
			seen["service "+pstr(p, "image")+":"+pstr(p, "version")] = true
		}
	}
	for _, want := range []string{
		"qits/qits-system-runner-go:2026.1222.191349 lab PINNED",
		"qits/qits-system-runner-go:2026.1222.100000 lab RUNNING",
		// A reported version is still kept under the archived Java runner's repository too (qits-4294).
		"qits/qits-system-runner:2026.1222.100000 lab RUNNING",
		"service qits/qits-system-runner-go:" + config.PinnedSystemRunnerVersion,
	} {
		if !seen[want] {
			t.Errorf("missing %q in %v", want, body)
		}
	}
	for _, roles := range [][]string{{"qits:desk"}, {"qits:target-runner"}} {
		if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "someone", roles...), "GET", "/system/api/pins", ""); st != 403 {
			t.Errorf("%v = %d, want 403", roles, st)
		}
	}
}
