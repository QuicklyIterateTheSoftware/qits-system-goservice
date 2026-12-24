package server_test

import (
	"strings"
	"testing"
	"time"
)

const (
	rtLab     = "00000000-0000-4000-8000-0000000000a1"
	rtUnknown = "00000000-0000-4000-8000-0000000000ff"
)

// aLab is a service with one target, lab, that no runner is connected for.
func aLab(t *testing.T) *portEnv {
	p := portStart(t)
	p.sql(`insert into target (id, name, slots_total, client_id, created_at, quarantined_at, quarantine_reason)
		values ($1, 'lab', 4, 'client-lab', now(), now(), 'new')`, rtLab)
	return p
}

// Every route of a target takes its name where it takes its id, and answers the same.
func TestATargetIsNamedByNameOrID(t *testing.T) {
	p := aLab(t)
	schedule := `{"days":["SAT"],"start":"9:00","end":"10:00","zone":"UTC"}`
	image := `{"runnerImage":"registry.qits.wohlben.eu/qits/qits-system-runner-go:2026.1223.7"}`
	mirror := `{"nodeMirrorImage":"registry.qits.wohlben.eu/qits/qits-mirror-node-go:2026.1224.7"}`
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "", "", 200},
		{"PATCH", "", `{"description":"the lab box"}`, 200},
		{"POST", "/greenlight", "", 200},
		{"GET", "/health", "", 200},
		{"POST", "/healthcheck", "", 409},
		{"POST", "/login-check", "", 409},
		{"POST", "/node-mirror/reset", `{"mirror":"git"}`, 202},
		{"POST", "/slots/recalculate", "", 200},
		{"PUT", "/runner-image", image, 200},
		{"DELETE", "/runner-image", "", 200},
		{"PUT", "/mirror-image", mirror, 200},
		{"DELETE", "/mirror-image", "", 200},
		{"POST", "/maintenance", `{"until":"2h"}`, 200},
		{"DELETE", "/maintenance", "", 200},
		{"POST", "/maintenance/schedules", schedule, 201},
		{"GET", "/maintenance/schedules", "", 200},
		{"DELETE", "/maintenance/schedules/" + rtUnknown, "", 404},
		{"POST", "/sign-ins", `{"harness":"claude"}`, 409},
		{"GET", "/sign-ins/none", "", 404},
		{"GET", "/docker/containers", "", 409},
		{"GET", "/docker/audit", "", 200},
	} {
		for _, target := range []string{"lab", rtLab, strings.ToUpper(rtLab)} {
			status, _, text := p.raw(p.admin(), c.method, "/system/api/targets/"+target+c.path, c.body)
			if status != c.status || strings.Contains(text, "No target") {
				t.Errorf("%s %s of %s = %d, want %d; %s", c.method, c.path, target, status, c.status, text)
			}
		}
		for _, target := range []string{"nowhere", rtUnknown} {
			if c.path == "/sign-ins/none" || c.path == "/docker/audit" && target == rtUnknown {
				continue
			}
			status, _, text := p.raw(p.admin(), c.method, "/system/api/targets/"+target+c.path, c.body)
			if status != 404 || !strings.Contains(text, "No target "+target) {
				t.Errorf("%s %s of %s = %d; %s", c.method, c.path, target, status, text)
			}
		}
	}
	p.want(204, p.admin(), "DELETE", "/system/api/targets/lab", "")
	p.want(404, p.admin(), "GET", "/system/api/targets/"+rtLab, "")
}

// The roles are checked first, so the name neither passes where the id does not, nor tells a
// caller without them whether the target is there.
func TestATargetsNameGivesNoRight(t *testing.T) {
	p := aLab(t)
	for _, target := range []string{"lab", rtLab, "nowhere"} {
		for path, c := range map[string][2]string{
			"":                    {"DELETE", "qits:system"},
			"/greenlight":         {"POST", "qits:agent"},
			"/maintenance":        {"DELETE", "qits:agent"},
			"/healthcheck":        {"POST", "qits:desk"},
			"/docker/audit":       {"GET", "qits:agent"},
			"/runner-image":       {"DELETE", "qits:system"},
			"/mirror-image":       {"DELETE", "qits:system"},
			"/registration-check": {"POST", "qits:target-runner-registration"},
		} {
			p.want(403, p.as("somebody", c[1]), c[0], "/system/api/targets/"+target+path, "")
		}
		p.want(401, "", "GET", "/system/api/targets/"+target, "")
	}
	// A registration token is held to the subject of the target that the name means.
	for _, target := range []string{"lab", rtLab} {
		if status, _, _ := p.raw(p.as("another-token", "qits:target-runner-registration"), "POST", "/system/api/targets/"+target+"/register", "{}"); status < 400 {
			t.Errorf("another target's token registered %s: %d", target, status)
		}
	}
}

// What has the form of an id is never read as a name, and no new name has that form.
func TestANameCannotStandForAnID(t *testing.T) {
	p := portStart(t)
	id, free := "a0000000-0000-4000-8000-000000000001", "b0000000-0000-4000-8000-000000000003"
	p.sql(`insert into target (id, name, slots_total, client_id, created_at) values ($1, 'lab', 4, 'c1', now()),
		('a0000000-0000-4000-8000-000000000002', $1::text, 4, 'c2', now()), ($2, $3, 4, 'c3', now())`, id, rtLab, free)
	if got := p.want(200, p.admin(), "GET", "/system/api/targets/"+id, ""); pstr(got, "name") != "lab" {
		t.Errorf("the name won: %v", pstr(got, "name"))
	}
	p.want(404, p.admin(), "DELETE", "/system/api/targets/"+free, "")
	for _, name := range []string{"c0000000-0000-4000-8000-000000000001", "c0000000000040008000000000000001"} {
		if got := p.want(400, p.admin(), "POST", "/system/api/targets", `{"name":"`+name+`"}`); !strings.Contains(pstr(got, "message"), "reads as an id") {
			t.Error(got)
		}
	}
}

// Only a name or an id reaches the database: it would answer the first of these with an error.
func TestWhatIsNeitherNameNorIDIsNotLookedUp(t *testing.T) {
	p := aLab(t)
	for _, ref := range []string{"a%00b", "%ff", "Lab", "lab%20", "lab%2F..%2Flab", "%25", "l_b", "1lab", strings.Repeat("a", 65), "%7B" + rtLab + "%7D",
		"urn:uuid:" + rtLab, strings.ReplaceAll(rtLab, "-", ""), "lab'--"} {
		p.want(404, p.admin(), "GET", "/system/api/targets/"+ref, "")
		p.want(404, p.admin(), "POST", "/system/api/targets/"+ref+"/greenlight", "")
		p.want(404, p.admin(), "GET", "/system/api/targets/"+ref+"/docker/containers", "")
		if ref != "lab%20" { // a filter is trimmed
			p.want(404, p.admin(), "GET", "/system/api/leases?targetId="+ref, "")
			p.want(404, p.admin(), "GET", "/system/api/work-volumes?targetId="+ref, "")
		}
	}
}

func TestTheFiltersTakeATargetsName(t *testing.T) {
	p := aLab(t)
	p.sql(`insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at, target_id, pin_target_id) values
		('00000000-0000-4000-8000-0000000000b1', 'WORKSPACE', 'qits-workspaces', '1', 'RUNNING', '{}', now(), $1, $1),
		('00000000-0000-4000-8000-0000000000b2', 'WORKSPACE', 'qits-other', '2', 'QUEUED', '{}', now(), null, null)`, rtLab)
	p.sql(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ('qits-workspaces', 'ws-1', $1, 'v', now())`, rtLab)
	for _, path := range []string{"/system/api/leases", "/system/api/work-volumes"} {
		for _, target := range []string{"lab", rtLab} {
			rows := p.want(200, p.admin(), "GET", path+"?targetId="+target, "")
			if plen(rows, "") != 1 {
				t.Fatalf("%s of %s: %v", path, target, rows)
			}
			checks(t, rows, map[string]any{"0.targetName": "lab"})
		}
		if rows := p.want(200, p.admin(), "GET", path+"?targetId="+rtUnknown, ""); plen(rows, "") != 0 {
			t.Errorf("%s of an unknown id: %v", path, rows)
		}
		if got := p.want(404, p.admin(), "GET", path+"?targetId=nowhere", ""); !strings.Contains(pstr(got, "message"), "No target nowhere") {
			t.Errorf("%s of an unknown name: %v", path, got)
		}
		// A service still sees its own only.
		if rows := p.want(200, p.as("dev-qits-other", "qits:system"), "GET", path+"?targetId=lab", ""); plen(rows, "") != 0 {
			t.Errorf("%s shows another owner's: %v", path, rows)
		}
	}
	checks(t, p.want(200, p.admin(), "GET", "/system/api/leases/00000000-0000-4000-8000-0000000000b1", ""),
		map[string]any{"pinTargetName": "lab", "avoidTargetName": nil, "projectSlug": nil})
}

// qits-4943: an answer names a project or a target once, by what a person sees. The two ids that
// stay have a reader: where a lease runs, and the target of a registration.
func TestTheAnswersNameNoTechnicalIDBesideAName(t *testing.T) {
	p := aLab(t)
	const lease = "00000000-0000-4000-8000-0000000000b1"
	p.sql(`insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at, project_id, target_id, pin_target_id) values
		($2, 'WORKSPACE', 'qits-workspaces', '1', 'RUNNING', '{}', now(), '00000000-0000-4000-8000-0000000000c1', $1, $1)`, rtLab, lease)
	p.sql(`insert into work_volume (owner_app, work_key, target_id, volume_name, created_at) values ('qits-workspaces', 'ws-1', $1, 'v', now())`, rtLab)
	for _, c := range []struct {
		path, row, name string
		gone            []string
	}{
		{"/system/api/leases", "0", "targetName", []string{"projectId", "pinTargetId"}},
		{"/system/api/leases/" + lease, "", "pinTargetName", []string{"projectId", "pinTargetId"}},
		{"/system/api/work-volumes", "0", "targetName", []string{"targetId"}},
		{"/system/api/targets/capacity?slotType=WORKSPACE", "targets.0", "name", []string{"id"}},
		{"/system/api/targets/usage", "targets.0", "name", []string{"id"}},
	} {
		row, ok := pat(p.want(200, p.admin(), "GET", c.path, ""), c.row).(map[string]any)
		if !ok || row[c.name] != "lab" {
			t.Fatalf("%s names no target: %v", c.path, row)
		}
		for _, field := range c.gone {
			if v, there := row[field]; there {
				t.Errorf("%s still answers %s = %v", c.path, field, v)
			}
		}
	}
	one := p.want(200, p.admin(), "GET", "/system/api/leases/"+lease, "")
	checks(t, one, map[string]any{"targetId": rtLab, "projectSlug": nil})
	if _, there := one.(map[string]any)["projectSlug"]; !there {
		t.Error("a slug that cannot be read is left out, not null")
	}

	// A pin on a target that is gone reads as none: the document says that null proves nothing.
	p.sql(`update lease set pin_target_id = $1`, rtUnknown)
	checks(t, p.want(200, p.admin(), "GET", "/system/api/leases/"+lease, ""), map[string]any{"pinTargetName": nil, "targetName": "lab"})
}

func TestALeaseIsPinnedByName(t *testing.T) {
	p := aLab(t)
	p.sql(`update target set capabilities='{"projectSessions":true}' where id=$1`, rtLab)
	owner := p.as("dev-qits-workspaces", "qits:system")
	lease := func(ref, more string) string {
		return `{"slotType":"WORKSPACE","ownerRef":"` + ref + `","spec":{"image":"` + mtWorkspaceImage + `","project":"p-1"},` + more + `}`
	}
	checks(t, p.want(201, owner, "POST", "/system/api/leases", lease("1", `"pinTargetId":"lab"`)),
		map[string]any{"pinTargetName": "lab"})
	checks(t, p.want(201, owner, "POST", "/system/api/leases", lease("2", `"avoidTargetId":"lab"`)),
		map[string]any{"avoidTargetName": "lab"})
	p.want(404, owner, "POST", "/system/api/leases", lease("3", `"pinTargetId":"nowhere"`))
	p.want(404, owner, "PUT", "/system/api/work-volumes/rel-rr-1?targetId=nowhere", "")
	// lab offers no release memory: the refusal shows that its name was found.
	if got := p.want(409, owner, "PUT", "/system/api/work-volumes/rel-rr-1?targetId=lab", ""); !strings.Contains(pstr(got, "message"), "lab") {
		t.Error(got)
	}
}

func TestANameThatIsAPathIsRefused(t *testing.T) {
	p := portStart(t)
	for _, name := range []string{"usage", "capacity", "warm-images"} {
		p.want(400, p.admin(), "POST", "/system/api/targets", `{"name":"`+name+`"}`)
	}
}

func TestAMaintenanceWindowTakesDurations(t *testing.T) {
	p := aLab(t)
	at := func(v any, path string) time.Time {
		t.Helper()
		got, err := time.Parse(time.RFC3339Nano, pstr(v, path))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return got
	}
	set := func(status int, body string) any {
		t.Helper()
		return p.want(status, p.admin(), "POST", "/system/api/targets/lab/maintenance", body)
	}
	for body, want := range map[string]time.Duration{`"2h"`: 2 * time.Hour, `"1h30m"`: 90 * time.Minute, `"1D"`: 24 * time.Hour, `"PT45M"`: 45 * time.Minute, `"90s"`: 90 * time.Second} {
		v := set(200, `{"until":`+body+`}`)
		if got := at(v, "maintenanceWindow.until").Sub(at(v, "maintenanceWindow.startsAt")); got != want {
			t.Errorf("%s lasts %s", body, got)
		}
	}
	// A duration in until counts from the start.
	v := set(200, `{"startsAt":"2099-01-01T00:00:00Z","until":"4h","endLeases":true}`)
	checks(t, v, map[string]any{"maintenanceWindow.until": "2099-01-01T04:00:00Z", "maintenanceWindow.leases": "END"})
	v = set(200, `{"startsAt":"30m","until":"1h"}`)
	if got := time.Until(at(v, "maintenanceWindow.startsAt")); got < 29*time.Minute || got > 30*time.Minute {
		t.Errorf("it starts in %s", got)
	}
	checks(t, set(200, `{"endLeases":false}`), map[string]any{"maintenanceWindow.leases": "DRAIN"})
	checks(t, set(200, `{"leases":"END","endLeases":true}`), map[string]any{"maintenanceWindow.leases": "END"})
	set(400, `{"leases":"DRAIN","endLeases":true}`)
	for _, bad := range []string{"0h", "PT0S", "-PT1H", "2 weeks", "soon", "h", "999999999d", "P999999D", "99999d99999d"} {
		set(400, `{"until":"`+bad+`"}`)
	}
}

func TestAReleaseQueueShowsOnEachTarget(t *testing.T) {
	p := aLab(t)
	p.sql(`update target set max_release_memory = 8000`)
	p.sql(`insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at, release_memory) values
		('00000000-0000-4000-8000-0000000000b1', 'RELEASE', 'qits-release', '1', 'QUEUED', '{}', now(), 100),
		('00000000-0000-4000-8000-0000000000b2', 'WORKSPACE', 'qits-other', '2', 'QUEUED', '{}', now(), null)`)
	checks(t, p.want(200, p.as("reader", "qits:agent"), "GET", "/system/api/targets", ""), map[string]any{"0.releaseMemory.queued": 1})
}
