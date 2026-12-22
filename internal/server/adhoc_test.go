package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The API of ADHOC leases (qits-4754): who may do what, and what each answer says.
func TestAdhocLeaseOverHTTP(t *testing.T) {
	s := connectedLab(t)
	const leases = "/system/api/leases"
	holder := "Bearer " + s.env.Idp.MintPerson(t, "bob-id", "qits:admin")
	body := `{"slotType":"ADHOC","ownerRef":"17","workKey":"ws-17","holder":"bob-id",
		"spec":{"image":"` + mtWorkspaceImage + `","env":{"QITS_TOKEN":"qits_tok_x"}}}`

	if st, _, _ := s.call("Bearer "+s.env.Idp.MintPerson(t, "bob-id", "qits:agent"), "POST", leases, body); st != http.StatusForbidden {
		t.Errorf("a holder without a lease owner's role creates one: %d", st)
	}
	st, v, _ := s.call(mtWorkspaceBearer, "POST", leases, body)
	if st != http.StatusCreated || v["state"] != "QUEUED" || v["holder"] != "bob-id" || v["host"] != nil || v["spec"] != nil {
		t.Fatalf("create = %d %v", st, v)
	}
	lease := leases + "/" + v["id"].(string)
	claim := `{"claimant":"cli-1","host":"laptop"}`
	report := `{"claimant":"cli-1","state":"RUNNING"}`

	as := func(claims map[string]any, roles ...string) string {
		return "Bearer " + s.env.Idp.MintWith(t, "bob-id", claims, roles...)
	}
	for name, c := range map[string]struct {
		bearer string
		status int
	}{
		"the owner app": {mtWorkspaceBearer, 403},
		"an operator":   {"Bearer " + s.env.Idp.MintPerson(t, "alice", "qits:admin"), 403},
		// Each of these names the holder's own sub.
		"the holder's git token":  {as(map[string]any{"credential_type": "workstation"}, "qits:git:external"), 403},
		"a git token with a role": {as(map[string]any{"credential_type": "workstation"}, "qits:admin"), 403},
		"a service":               {as(nil, "qits:system", "qits:admin"), 403},
		"a service as a person":   {as(map[string]any{"credential_type": "cli"}, "qits:system", "qits:admin"), 403},
		"a client":                {as(nil, "qits:admin"), 403},
		"an agent":                {as(map[string]any{"context_kind": "workspace"}, "qits:agent"), 403},
		"a desk session":          {as(map[string]any{"context_kind": "desk"}, "qits:desk", "qits:desk-admin"), 403},
		"a desk as a person":      {as(map[string]any{"context_kind": "desk", "credential_type": "cli"}, "qits:desk-admin"), 403},
		"an exchanged token":      {as(map[string]any{"credential_type": "cli", "act": map[string]string{"sub": "dev-qits-workspaces"}}, "qits:admin"), 403},
	} {
		if st, v, _ := s.call(c.bearer, "POST", lease+"/claim", claim); st != c.status || v["spec"] != nil {
			t.Errorf("%s claims: %d %v", name, st, v)
		}
		if st, _, _ := s.call(c.bearer, "POST", lease+"/report", report); st != c.status {
			t.Errorf("%s reports: %d", name, st)
		}
	}
	for _, path := range []string{"/claim", "/report"} {
		if st, _, _ := s.call(holder, "POST", lease+path, "{"); st != http.StatusBadRequest {
			t.Errorf("%s of no JSON = %d", path, st)
		}
	}

	st, v, _ = s.call(holder, "POST", lease+"/claim", claim)
	spec, _ := v["spec"].(map[string]any)
	got, _ := v["lease"].(map[string]any)
	if st != 200 || got["state"] != "GRANTED" || got["host"] != "laptop" || spec["env"].(map[string]any)["QITS_TOKEN"] != "qits_tok_x" {
		t.Fatalf("claim = %d %v", st, v)
	}
	if st, v, _ := s.call(holder, "POST", lease+"/report", report); st != 200 || v["state"] != "RUNNING" {
		t.Fatalf("report = %d %v", st, v)
	}

	for _, c := range [][2]string{{"GET", "/logs"}, {"GET", "/log-page"}, {"GET", "/execs"}, {"POST", "/refresh"}} {
		if st, v, _ := s.call(s.alice, c[0], lease+c[1], ""); st != 409 || v["code"] != "LEASE_IS_ADHOC" {
			t.Errorf("%s %s = %d %v", c[0], c[1], st, v)
		}
	}
	if st, _, _ := s.call(s.alice, "GET", "/system/api/targets/capacity?slotType=ADHOC", ""); st != 400 {
		t.Errorf("capacity of ADHOC = %d", st)
	}
	if st, v, _ := s.call(s.alice, "PATCH", "/system/api/targets/"+s.lab, `{"maximums":{"ADHOC":1}}`); st != 200 || strings.Contains(strings.ToUpper(toText(v["maximums"])), "ADHOC") {
		t.Errorf("a maximum of ADHOC = %d %v", st, v["maximums"])
	}
	_, _, list := s.call(s.alice, "GET", leases+"?slotType=ADHOC", "")
	if len(list) != 1 || list[0].(map[string]any)["claimant"] != nil {
		t.Errorf("list = %v", list)
	}

	if st, v, _ := s.call(mtWorkspaceBearer, "DELETE", lease, ""); st != 200 || v["state"] != "ENDING" {
		t.Fatalf("end = %d %v", st, v)
	}
	if st, v, _ := s.call(holder, "POST", lease+"/report", report); st != 200 || v["state"] != "ENDING" {
		t.Fatalf("report while ENDING = %d %v", st, v)
	}
	if st, v, _ := s.call(holder, "POST", lease+"/report", `{"claimant":"cli-1","state":"ENDED"}`); st != 200 || v["state"] != "ENDED" {
		t.Fatalf("last report = %d %v", st, v)
	}
	if st, v, _ := s.call(holder, "POST", lease+"/report", report); st != 410 || v["code"] != "LEASE_ENDED" {
		t.Fatalf("report after the end = %d %v", st, v)
	}
}

func toText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
