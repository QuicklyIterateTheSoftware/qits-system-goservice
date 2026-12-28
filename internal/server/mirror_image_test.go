package server_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// PUT and DELETE /system/api/targets/{id}/mirror-image (qits-5049), after the runner image's doors.
func TestMirrorImageDoors(t *testing.T) {
	const (
		tag = "2026.1224.7"
		own = "registry.qits.wohlben.eu/qits/qits-mirror-node-go:" + tag
		set = `{"nodeMirrorImage":"` + own + `"}`
	)
	s := connectedLab(t)
	s.sql(`update target set git_mirror=true, node_mirror_client_id='m', node_mirror_client_secret='s' where id=$1`, s.lab)
	path := "/system/api/targets/lab/mirror-image"
	svc := "registry.qits.wohlben.eu/qits/qits-mirror-node-go:" + config.PinnedMirrorNodeImageVersion
	onService := map[string]any{"nodeMirrorPin.source": "SERVICE", "nodeMirrorPin.image": svc, "nodeMirrorPin.version": config.PinnedMirrorNodeImageVersion}

	unpinned := func(t *testing.T) {
		t.Helper()
		status, body, _ := s.call(s.alice, "GET", "/system/api/targets/lab", "")
		s.expect(status, 200, body)
		if v, present := body["nodeMirrorImage"]; !present || v != nil {
			t.Errorf("nodeMirrorImage = %v (present %v), want null", v, present)
		}
		checks(t, body, onService)
	}
	unpinned(t)

	for _, role := range []string{"qits:agent", "qits:system", "qits:desk", "qits:target-runner"} {
		bearer := "Bearer " + s.env.Idp.MintSub(t, "someone", role)
		for _, c := range [][2]string{{"PUT", set}, {"DELETE", ""}} {
			if st, _, _ := s.call(bearer, c[0], path, c[1]); st != 403 {
				t.Errorf("%s %s = %d, want 403", role, c[0], st)
			}
		}
	}
	for _, body := range []string{`{}`, `{"nodeMirrorImage":null}`, `{"nodeMirrorImage":""}`, `{"nodeMirrorImage":42}`, `{"nodeMirrorImage":`,
		`{"nodeMirrorImage":"registry.qits.wohlben.eu/qits/qits-system-runner-go:1"}`, `{"nodeMirrorImage":"ghcr.io/qits/qits-mirror-node-go:1"}`,
		`{"nodeMirrorImage":"registry.qits.wohlben.eu/qits/qits-mirror-node:1"}`} {
		if st, obj, _ := s.call(s.alice, "PUT", path, body); st != 400 {
			t.Errorf("%s = %d %v, want 400", body, st, obj)
		}
	}
	if st, _, _ := s.call(s.alice, "PUT", "/system/api/targets/nowhere/mirror-image", set); st != 404 {
		t.Errorf("unknown target = %d, want 404", st)
	}

	s.env.Artifacts.Missing("qits/qits-mirror-node-go", tag)
	status, body, _ := s.call(s.alice, "PUT", path, set)
	s.expect(status, 422, body)
	if want := own + " is not in the registry: qits-artifacts has no tag " + tag + " of qits/qits-mirror-node-go"; body["message"] != want || body["code"] != "MIRROR_IMAGE_NOT_IN_REGISTRY" {
		t.Errorf("refusal = %v, want %q", body, want)
	}
	s.env.Artifacts.Reset()
	s.env.Artifacts.SetDown(true)
	status, body, _ = s.call(s.alice, "PUT", path, set)
	s.expect(status, 503, body)
	if body["code"] != "REGISTRY_UNAVAILABLE" {
		t.Errorf("refusal = %v", body)
	}
	s.env.Artifacts.Reset()
	unpinned(t)

	status, body, _ = s.call(s.alice, "PUT", path, set)
	s.expect(status, 200, body)
	checks(t, body, map[string]any{"nodeMirrorImage": own, "nodeMirrorPin.source": "TARGET", "nodeMirrorPin.image": own,
		"nodeMirrorPin.version": tag, "connectionState": "CONNECTED", "runnerPin.source": "SERVICE"})
	s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool {
		nm, _ := e.Raw["nodeMirror"].(map[string]any)
		return e.Type == protocol.TypeAck && nm["image"] == own
	})
	if asked := s.env.Artifacts.Asked(); len(asked) != 1 || asked[0] != "qits/qits-mirror-node-go:"+tag {
		t.Errorf("asked qits-artifacts about %v", asked)
	}
	// The list shows it too.
	_, _, rows := s.call(s.alice, "GET", "/system/api/targets", "")
	if len(rows) != 1 || rows[0].(map[string]any)["nodeMirrorImage"] != own {
		t.Errorf("list = %v", rows)
	}

	// The registry gc is told to keep it, and the service pin, though no target follows that now.
	status, body, _ = s.call("Bearer "+s.env.Idp.MintSub(t, "dev-qits-orchestrator", "qits:system"), "GET", "/system/api/pins", "")
	s.expect(status, 200, body)
	kept := map[string]bool{}
	pins, _ := body["pins"].([]any)
	for _, raw := range pins {
		p := raw.(map[string]any)
		kept[pstr(p, "image")+":"+pstr(p, "version")] = true
	}
	for _, want := range []string{"qits/qits-mirror-node-go:" + tag, "qits/qits-mirror-node-go:" + config.PinnedMirrorNodeImageVersion,
		"qits/qits-system-runner-go:" + config.PinnedSystemRunnerVersion} {
		if !kept[want] {
			t.Errorf("%s is not in the pins %v", want, kept)
		}
	}

	s.env.Artifacts.SetDown(true)
	status, body, _ = s.call(s.alice, "DELETE", path, "")
	s.expect(status, 200, body)
	unpinned(t)
	s.env.Artifacts.Reset()

	_, _, rows = s.call(s.alice, "GET", "/system/api/targets/lab/docker/audit", "")
	ops := map[string]int{}
	for _, row := range rows {
		ops[pstr(row, "operation")+" "+pstr(row, "actor")+" "+pstr(row, "outcome")]++
	}
	if ops["MIRROR_IMAGE_SET alice SET"] != 1 || ops["MIRROR_IMAGE_CLEAR alice CLEARED"] != 1 {
		t.Errorf("audit = %v", ops)
	}
}
