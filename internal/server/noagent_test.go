package server_test

import (
	"testing"
)

// qits-4213: the AGENT slot type is removed. An older CLI or runner that still sends an agent
// reservation or an agent maximum is answered as if it had not: the member is ignored, never
// refused. A lease of slot type AGENT is refused, as any unknown type is.
func TestNoAgentOlderCallersAgentMembersAreIgnored(t *testing.T) {
	s := connectedLab(t)

	status, body, _ := s.call(s.alice, "POST", "/system/api/targets",
		`{"name":"old-cli-agent","description":"declared by an older CLI","reservations":{"agent":2,"workspace":2,"desk":1}}`)
	s.expect(status, 201, body)
	if _, has := at(body, "target.reservations").(map[string]any)["agent"]; has {
		t.Errorf("reservations still name agent: %v", at(body, "target.reservations"))
	}
	s.want(body, "target.reservations.workspace", 2)
	s.want(body, "target.reservations.desk", 1)
	id := at(body, "target.id").(string)

	status, body, _ = s.call(s.alice, "PATCH", "/system/api/targets/"+id,
		`{"reservations":{"agent":1,"workspace":1},"maximums":{"agent":3,"workspace":4}}`)
	s.expect(status, 200, body)
	s.want(body, "reservations.workspace", 1)
	s.want(body, "maximums.workspace", 4)
	if _, has := at(body, "maximums").(map[string]any)["agent"]; has {
		t.Errorf("maximums still name agent: %v", at(body, "maximums"))
	}

	status, body, _ = s.call(mtWorkspaceBearer, "POST", "/system/api/leases",
		`{"slotType":"AGENT","ownerRef":"agent-run","spec":{"image":"`+mtWorkspaceImage+`","user":"1000"}}`)
	s.expect(status, 400, body)
}
