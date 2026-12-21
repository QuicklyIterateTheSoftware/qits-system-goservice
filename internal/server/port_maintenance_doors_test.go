package server_test

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/ids"
)

// The maintenance and host cleanup doors' input checks that the qits-3705 / qits-4262 suites leave
// out: each is refused before the service is asked, and a window or schedule given in the other
// accepted spelling is taken.
func TestPortMaintenanceAndCleanupDoorInputChecks(t *testing.T) {
	s := connectedLab(t)
	bad := "/system/api/targets/not-a-uuid/maintenance"

	for _, c := range []struct {
		method, path, body string
		msg                string
	}{
		{"POST", s.path(), `{"startsAt":`, "invalid JSON body"},
		{"POST", bad, `{}`, ""},
		{"POST", s.path(), `{"startsAt":"soon"}`, "startsAt is an ISO-8601 instant"},
		{"DELETE", bad, "", ""},
		{"GET", bad + "/schedules", "", ""},
		{"POST", s.path() + "/schedules", `{"start":`, "invalid JSON body"},
		{"POST", s.path() + "/schedules", `null`, "needs a start, an end and a zone"},
		{"POST", s.path() + "/schedules", "", "needs a start, an end and a zone"},
		{"POST", bad + "/schedules", `{"start":"01:00","end":"02:00","zone":"UTC"}`, ""},
		{"POST", s.path() + "/schedules", `{"end":"02:00","zone":"UTC"}`, "needs its start, HH:mm"},
		{"POST", s.path() + "/schedules", `{"start":"01:00","zone":"UTC"}`, "needs its end, HH:mm"},
		{"POST", s.path() + "/schedules", `{"start":"01:00","end":"2am","zone":"UTC"}`, "end is a time of day"},
		{"DELETE", bad + "/schedules/" + ids.New().String(), "", ""},
		{"POST", "/system/api/targets/" + s.lab + "/docker/gc/build-cache", `{"builderKeepStorageBytes":-1}`, "builderKeepStorageBytes is at least 0"},
	} {
		want := 400
		if strings.HasPrefix(c.path, bad) {
			// A target id that is not a UUID names no target.
			want, c.msg = 404, "No target not-a-uuid"
		}
		status, obj, _ := s.call(s.alice, c.method, c.path, c.body)
		if status != want || !strings.Contains(pstr(obj, "message"), c.msg) {
			t.Errorf("%s %s %s = %d %v, want %d %q", c.method, c.path, c.body, status, obj, want, c.msg)
		}
	}

	// An instant to the minute is an instant too, and a schedule's lifecycle answers 201 then 204.
	status, obj, _ := s.call(s.alice, "POST", s.path(), `{"startsAt":"2099-01-01T10:00Z","until":"2099-01-01T12:00+01:00","reason":"later"}`)
	s.expect(status, 200, obj)
	status, obj, _ = s.call(s.alice, "POST", s.path()+"/schedules", `{"days":["mon","SUNDAY"],"start":"01:00","end":"02:00","zone":"UTC"}`)
	s.expect(status, 201, obj)
	_, _, rows := s.call("Bearer "+s.env.Idp.MintSub(t, "x", "qits:agent"), "GET", s.path()+"/schedules", "")
	if len(rows) != 1 {
		t.Fatalf("schedules = %v", rows)
	}
	if st, _, _ := s.call(s.alice, "DELETE", s.path()+"/schedules/"+pstr(rows, "0.id"), ""); st != 204 {
		t.Errorf("remove schedule = %d, want 204", st)
	}
	if st, _, _ := s.call(s.alice, "DELETE", s.path()+"/schedules/"+ids.New().String(), ""); st != 404 {
		t.Errorf("remove of no schedule = %d, want 404", st)
	}
	status, obj, _ = s.call(s.alice, "DELETE", s.path(), "")
	s.expect(status, 200, obj)
}
