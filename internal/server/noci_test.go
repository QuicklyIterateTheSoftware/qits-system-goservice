package server_test

import (
	"testing"
)

// qits-4010: the CI slot type is removed. An older CLI or runner that still sends a ci reservation,
// a ci maximum or builds on a lease is answered as if it had not: the member is ignored, never
// refused. A lease of slot type CI is refused, as any unknown type is.
func TestNoCIOlderCallersCiMembersAreIgnored(t *testing.T) {
	s := connectedLab(t)

	status, body, _ := s.call(s.alice, "POST", "/system/api/targets",
		`{"name":"old-cli","description":"declared by an older CLI","reservations":{"ci":2,"workspace":2,"desk":1}}`)
	s.expect(status, 201, body)
	if _, has := at(body, "target.reservations").(map[string]any)["ci"]; has {
		t.Errorf("reservations still name ci: %v", at(body, "target.reservations"))
	}
	s.want(body, "target.reservations.workspace", 2)
	s.want(body, "target.reservations.desk", 1)
	id := at(body, "target.id").(string)

	status, body, _ = s.call(s.alice, "PATCH", "/system/api/targets/"+id,
		`{"reservations":{"ci":1,"workspace":1},"maximums":{"ci":3,"workspace":4}}`)
	s.expect(status, 200, body)
	s.want(body, "reservations.workspace", 1)
	s.want(body, "maximums.workspace", 4)
	if _, has := at(body, "maximums").(map[string]any)["ci"]; has {
		t.Errorf("maximums still name ci: %v", at(body, "maximums"))
	}

	status, body, _ = s.call(mtWorkspaceBearer, "POST", "/system/api/leases",
		`{"slotType":"WORKSPACE","ownerRef":"old-run","builds":true,"spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1"}}`)
	s.expect(status, 201, body)
	if _, has := body["builds"]; has {
		t.Errorf("the lease still answers builds: %v", body)
	}

	status, body, _ = s.call(mtWorkspaceBearer, "POST", "/system/api/leases",
		`{"slotType":"CI","ownerRef":"ci-run","spec":{"image":"`+mtWorkspaceImage+`","user":"1000"}}`)
	s.expect(status, 400, body)
}
