package server_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// The image build doors (qits-5338) over HTTP and a real runner socket.
func TestLeaseImageBuildDoors(t *testing.T) {
	s := connectedLab(t)
	s.sql(`update target set capabilities = capabilities || '{"sharedBuilder":true}'::jsonb where id=$1`, s.lab)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	door := "/system/api/leases/" + s.releaseOnLab("rel-build") + "/image-builds/image.1"
	asked := make(chan map[string]any, 8)
	s.runner.OnImageBuild(func(req map[string]any) map[string]any {
		asked <- req
		return map[string]any{"type": protocol.TypeImageBuildResult, "requestId": req["requestId"], "status": "OK", "address": "tcp://b:1234", "detail": nil}
	})

	for _, bearer := range []string{rel, rel, s.alice} {
		status, obj, _ := s.call(bearer, "PUT", door, `{"image":"qits/x"}`)
		s.expect(status, 200, obj)
		if detail, there := obj["detail"]; obj["address"] != "tcp://b:1234" || detail != nil || !there {
			t.Errorf("begin = %v", obj)
		}
		if f := <-asked; f["op"] != "BEGIN" || f["buildId"] != "image.1" || f["image"] != "qits/x" {
			t.Errorf("frame = %v", f)
		}
	}
	status, obj, _ := s.call(rel, "DELETE", door, "")
	s.expect(status, 204, obj)
	if f := <-asked; f["op"] != "END" || f["buildId"] != "image.1" || f["image"] != nil {
		t.Errorf("frame = %v", f)
	}

	for _, bad := range []string{``, `{}`, `{"image":" "}`, `{"image":1}`, `[`} {
		if st, obj, _ := s.call(rel, "PUT", door, bad); st != 400 {
			t.Errorf("begin %s = %d %v, want 400", bad, st, obj)
		}
	}
	for _, method := range []string{"PUT", "DELETE"} {
		if st, obj, _ := s.call(rel, method, door+"%20x", `{"image":"qits/x"}`); st != 400 {
			t.Errorf("%s of a malformed id = %d %v, want 400", method, st, obj)
		}
		if st, obj, _ := s.call(mtWorkspaceBearer, method, door, `{"image":"qits/x"}`); st != 403 || obj["code"] != "NOT_YOUR_LEASE" {
			t.Errorf("another owner's %s = %d %v", method, st, obj)
		}
		agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")
		// Its role is refused, before the lease is looked at.
		if st, obj, _ := s.call(agent, method, door, `{"image":"qits/x"}`); st != 403 || obj["code"] == "NOT_YOUR_LEASE" {
			t.Errorf("an agent's %s = %d %v", method, st, obj)
		}
	}
	if len(asked) != 0 {
		t.Errorf("a refused call asked the runner %d times", len(asked))
	}
}
