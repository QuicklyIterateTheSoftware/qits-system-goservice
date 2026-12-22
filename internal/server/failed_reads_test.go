package server_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
)

// A read that failed is never answered as a thing that is missing (qits-4388): callers end what
// they hold on a 404.
func TestAFailedReadIsNotAMissingThing(t *testing.T) {
	s := connectedLab(t)
	scriptRunner(s)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	lease := s.releaseOnLab("rr-failed-read")
	exec := ids.New().String()
	s.sql(`insert into lease_exec (id, lease_id, argv, env_keys, secret_env, state, exit_code, created_at, started_at, ended_at)
		values ($1, $2, '["make"]'::jsonb, '[]'::jsonb, false, 'EXITED', 1, now(), now(), now())`, exec, lease)
	leases := "/system/api/leases/"

	for name, c := range map[string]struct{ table, bearer, method, path, missing string }{
		"a lease's log page": {"lease", rel, "GET", leases + lease + "/log-page", leases + ids.New().String() + "/log-page"},
		"a lease":            {"lease", rel, "GET", leases + lease, leases + ids.New().String()},
		"the end of a lease": {"lease", rel, "DELETE", leases + lease, leases + ids.New().String()},
		"a lease's log":      {"lease", s.alice, "GET", leases + lease + "/logs", leases + ids.New().String() + "/logs"},
		"a command":          {"lease_exec", rel, "GET", leases + lease + "/execs/" + exec, leases + lease + "/execs/" + ids.New().String()},
		"the end of a command": {"lease_exec", rel, "POST", leases + lease + "/execs/" + exec + "/cancel",
			leases + lease + "/execs/" + ids.New().String() + "/cancel"},
		"a target's containers": {"target", s.alice, "GET", "/system/api/targets/" + s.lab + "/docker/containers",
			"/system/api/targets/nowhere/docker/containers"},
	} {
		t.Run(name, func(t *testing.T) {
			if st, obj, _ := s.call(c.bearer, c.method, c.missing, ""); st != 404 {
				t.Errorf("a missing one = %d %v, want 404", st, obj)
			}
			s.sql(`alter table ` + c.table + ` rename to unreadable`)
			defer s.sql(`alter table unreadable rename to ` + c.table)
			if st, obj, _ := s.call(c.bearer, c.method, c.path, ""); st != 500 || obj["code"] != nil {
				t.Errorf("a read that failed = %d %v, want 500 and no code", st, obj)
			}
		})
	}
}

// The step log is gone only when the runner says the lease has no container (qits-4388): qits-release
// ends the lease on a 404, and the log with it.
func TestLogPageOfAContainerThatCouldNotBeLookedFor(t *testing.T) {
	s := connectedLab(t)
	sc := scriptRunner(s)
	rel := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	lease := s.releaseOnLab("rr-lookup")
	page := "/system/api/leases/" + lease + "/log-page"
	other := `{"Names":"other","Labels":"a=b"}`
	for name, c := range map[string]struct {
		status, body string
		want         int
		code         any
	}{
		"docker failed":        {"FAILED", "boom", 502, "DOCKER_FAILED"},
		"docker was late":      {"TIMEOUT", "late", 504, "DOCKER_TIMEOUT"},
		"an unreadable list":   {"OK", `[{"Names":`, 502, "DOCKER_FAILED"},
		"an unreadable line":   {"OK", other + "\n{\"Names\":", 502, "DOCKER_FAILED"},
		"no such container":    {"OK", "[" + other + "]", 404, "STEP_LOG_GONE"},
		"no containers at all": {"OK", "", 404, "STEP_LOG_GONE"},
	} {
		sc.on("LIST_CONTAINERS", c.status, c.body)
		if st, obj, _ := s.call(rel, "GET", page, ""); st != c.want || obj["code"] != c.code {
			t.Errorf("%s = %d %v, want %d %v", name, st, obj, c.want, c.code)
		}
	}

	s.runner.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.env.Registry.Connected(s.lab) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st, obj, _ := s.call(rel, "GET", page, ""); st != 409 || obj["code"] != "TARGET_UNAVAILABLE" {
		t.Errorf("a target that is not connected = %d %v, want 409 TARGET_UNAVAILABLE", st, obj)
	}
}
