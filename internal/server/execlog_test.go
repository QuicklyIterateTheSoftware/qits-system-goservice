package server_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// A command's log read answers as the Java service did (qits-3969): a command qits-system knows is
// never a 404. A runner that has no such command (its container was recreated) is 409
// EXEC_LOG_GONE; a runner that does not hold the lease running now is 409 TARGET_UNAVAILABLE, which
// qits-release reads again; so is a target that is not connected. Only a command qits-system does
// not know is 404 NO_SUCH_EXEC.
func TestExecLogReadRefusalsMatchJava(t *testing.T) {
	s := connectedLab(t)
	lease := s.runningOnLab("run-log")
	exec := ids.New().String()
	s.sql(`insert into lease_exec (id, lease_id, argv, env_keys, secret_env, state, exit_code, created_at, started_at, ended_at)
		values ($1, $2, '["make"]'::jsonb, '[]'::jsonb, false, 'EXITED', 1, now(), now(), now())`, exec, lease)
	logPage := "/system/api/leases/" + lease + "/execs/" + exec + "/log-page"

	answer := func(status, detail string) {
		s.runner.OnExec(func(req map[string]any) map[string]any {
			return map[string]any{"type": protocol.TypeExecResult, "requestId": req["requestId"],
				"status": status, "detail": detail, "execs": []any{}}
		})
	}
	read := func(path string, wantStatus int, wantCode string) map[string]any {
		t.Helper()
		status, body, _ := s.call(mtWorkspaceBearer, "GET", path, "")
		if status != wantStatus || body["code"] != wantCode {
			t.Fatalf("GET %s = %d %v, want %d %s", path, status, body, wantStatus, wantCode)
		}
		return body
	}

	answer("NOT_FOUND", "no exec "+exec+" in lease "+lease)
	read(logPage, 409, "EXEC_LOG_GONE")

	answer("NOT_FOUND", "no lease "+lease+" running")
	read(logPage, 409, "TARGET_UNAVAILABLE")

	answer("NOT_FOUND", "")
	read(logPage, 409, "TARGET_UNAVAILABLE")

	answer("REFUSED", "the runner refused it")
	read(logPage, 409, "EXEC_REFUSED")

	answer("REFUSED", "its log is withheld: the secret is lost")
	read(logPage, 409, "EXEC_LOG_WITHHELD")

	answer("ERROR", "docker failed")
	read(logPage, 502, "DOCKER_FAILED")

	read("/system/api/leases/"+lease+"/execs/"+ids.New().String()+"/log-page", 404, "NO_SUCH_EXEC")

	s.runner.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.env.Registry.Connected(s.lab) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	read(logPage, 409, "TARGET_UNAVAILABLE")
}
