package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// nodesLab is a connected target whose runner knows the two modes of nodes-15.
func nodesLab(t *testing.T) *maintenanceSuite {
	t.Helper()
	s := connectedLab(t)
	s.runner.NodeModes = true
	if err := s.runner.Hello(4, "qits-system-runner-dot-claude-lab"); err != nil {
		t.Fatal(err)
	}
	s.runner.AwaitFrame(t, 5*time.Second, func(e protocol.Envelope) bool { return e.Type == protocol.TypeAck })
	return s
}

// maintain sets a maintenance window of the target that ends after d.
func (s *maintenanceSuite) maintain(d time.Duration) {
	s.t.Helper()
	until := time.Now().UTC().Add(d).Format(time.RFC3339)
	if status, body := s.rawCall(s.alice, "POST", s.path(), `{"until":"`+until+`"}`); status != 200 {
		s.t.Fatal(status, body)
	}
}

func TestThePauseOfATunnelIsAskedOfTheRunnerAndLeavesTwoRows(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	var before []auditRow
	g.install(s, func(req map[string]any) map[string]any {
		before = s.audit("DOCKER_TUNNEL_PAUSE")
		return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
	})
	s.maintain(time.Hour)
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":15,"reason":"the trial T3"}`)
	if status != 200 || !strings.Contains(body, `"backAt":"2026-12-27T20:15:00Z"`) || !strings.Contains(body, `"cutOff":[]`) {
		t.Fatal(status, body)
	}
	sent := g.sent()
	if len(sent) != 1 || sent[0]["op"] != "TUNNEL_PAUSE" || sent[0]["minutes"] != 15.0 || strings.Contains(asJSON(sent[0]), "T3") {
		t.Fatal("the runner was sent", sent)
	}
	if len(before) != 1 || before[0].outcome != "ASKED" || before[0].actor != "alice" || before[0].args != `{"cutOff": [], "reason": "the trial T3", "minutes": 15}` {
		t.Errorf("before the machine was asked the audit had %+v", before)
	}
	if after := s.audit("DOCKER_TUNNEL_PAUSE"); len(after) != 2 || after[1].outcome != "OK" {
		t.Errorf("at the end the audit has %+v", after)
	}
}

func TestTheUseOffIsAskedOfTheRunner(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		return dockerResult(req, "OK", `{"said":"the routes are gone"}`)
	})
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"a trial"}`)
	if status != 200 || !strings.Contains(body, "the routes are gone") {
		t.Fatal(status, body)
	}
	if sent := g.sent(); len(sent) != 1 || sent[0]["op"] != "USE_OFF" || sent[0]["minutes"] != nil {
		t.Fatal("the runner was sent", sent)
	}
	if rows := s.audit("DOCKER_USE_OFF"); len(rows) != 2 || rows[0].outcome != "ASKED" || rows[1].outcome != "OK" {
		t.Errorf("the audit has %+v", rows)
	}
}

func TestWhatTheMachineRefusesOrCannotDoIsSaid(t *testing.T) {
	s := nodesLab(t)
	s.maintain(time.Hour)
	for answer, want := range map[string]int{"REFUSED": 409, "FAILED": 502, "OK": 502} {
		g := &gcRunner{}
		g.install(s, func(req map[string]any) map[string]any {
			r := dockerResult(req, answer, "")
			r["stderr"] = "a pause runs already"
			return r
		})
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":1,"reason":"x"}`)
		if status != want || answer != "OK" && !strings.Contains(body, "a pause runs already") || answer == "REFUSED" && !strings.Contains(body, "NODE_REFUSED") {
			t.Errorf("%s: %d %s", answer, status, body)
		}
	}
}

func TestAPauseHasALimitAndAReason(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{}`) })
	for _, body := range []string{`{"minutes":0,"reason":"x"}`, `{"minutes":16,"reason":"x"}`, `{"reason":"x"}`, `{"minutes":5}`, `{"minutes":5,"reason":" "}`,
		`{"minutes":5,"reason":"a\nb"}`, `{"minutes":5,"reason":"` + strings.Repeat("x", 201) + `"}`} {
		if status, answer := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", body); status != 400 {
			t.Errorf("%.40s: %d %s", body, status, answer)
		}
	}
	if status, _ := s.rawCall(s.alice, "POST", "/system/api/targets/none/use-off", `{"reason":"x"}`); status != 404 {
		t.Error("an unknown target:", status)
	}
	if sent := g.sent(); len(sent) != 0 {
		t.Error("the runner was sent", sent)
	}
}

func TestOnlyAdminsAskAMachine(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"said":"done"}`) })
	for role, want := range map[string]int{"qits:admin": 200, "qits:admin-agent": 200, "qits:desk-admin": 200, "qits:desk": 403, "qits:agent": 403, "qits:system": 403} {
		bearer := "Bearer " + s.env.Idp.MintSub(t, "someone", role)
		if status, body := s.rawCall(bearer, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`); status != want {
			t.Errorf("%s: %d %s", role, status, body)
		}
	}
}

// A runner from before drops the frame and never answers.
func TestARunnerFromBeforeIsNotAsked(t *testing.T) {
	s := connectedLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{}`) })
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`)
	if status != 409 || !strings.Contains(body, "RUNNER_TOO_OLD") || len(g.sent()) != 0 || len(s.audit("DOCKER_USE_OFF")) != 0 {
		t.Errorf("%d %s, sent %v", status, body, g.sent())
	}
}

// The pause may cut off the very caller that asks for it.
func TestTheOutcomeIsKeptWhenTheCallerIsCutOff(t *testing.T) {
	s := nodesLab(t)
	s.maintain(time.Hour)
	ctx, cut := context.WithCancel(context.Background())
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		cut()
		time.Sleep(200 * time.Millisecond)
		return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
	})
	req, err := http.NewRequestWithContext(ctx, "POST", s.env.URL+"/system/api/targets/lab/tunnel-pause", strings.NewReader(`{"minutes":15,"reason":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", s.alice)
	req.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("the caller was not cut off")
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		rows := s.audit("DOCKER_TUNNEL_PAUSE")
		if len(rows) == 2 && rows[1].outcome == "OK" {
			return
		}
		if len(rows) > 1 || time.Now().After(end) {
			t.Fatalf("the audit has %+v", rows)
		}
	}
}

// A target that is offline for 5 minutes loses its releases, and a pause may take 15 (nodes-15).
func TestAPauseNeedsAMaintenanceWindowThatIsLongEnough(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
	})
	pause := func(want int, code string) {
		t.Helper()
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":10,"reason":"x"}`)
		if status != want || !strings.Contains(body, code) {
			t.Errorf("%d %s, want %d %s", status, body, want, code)
		}
	}
	pause(409, "NOT_IN_MAINTENANCE")
	s.maintain(14 * time.Minute)
	pause(409, "NOT_IN_MAINTENANCE")
	if len(g.sent()) != 0 || len(s.audit("DOCKER_TUNNEL_PAUSE")) != 0 {
		t.Error("the runner was sent", g.sent())
	}
	s.maintain(16 * time.Minute)
	pause(200, "backAt")
	if status, body := s.rawCall(s.alice, "POST", s.path(), `{}`); status != 200 {
		t.Fatal(status, body)
	}
	pause(200, "backAt")
}

func TestAPauseIsRefusedWhileItWouldEndWork(t *testing.T) {
	for name, c := range map[string]struct {
		work func(s *maintenanceSuite)
		says string
	}{
		"a lease of a release":           {func(s *maintenanceSuite) { s.releaseOnLab("rel-rr-1") }, "release rel-rr-1"},
		"a release between two steps":    {func(s *maintenanceSuite) { s.volume("rel-rr-2", "null") }, "release rel-rr-2"},
		"a workspace that is starting":   {func(s *maintenanceSuite) { s.sql(`update lease set state='GRANTED' where id=$1`, s.runningOnLab("17")) }, "lease 17, which is GRANTED"},
		"a workspace that is ending":     {func(s *maintenanceSuite) { s.sql(`update lease set state='ENDING' where id=$1`, s.runningOnLab("17")) }, "lease 17, which is ENDING"},
		"a release that is over is none": {func(s *maintenanceSuite) { s.volume("rel-rr-3", "now()") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := nodesLab(t)
			g := &gcRunner{}
			g.install(s, func(req map[string]any) map[string]any {
				return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
			})
			c.work(s)
			s.maintain(time.Hour)
			status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":1,"reason":"x"}`)
			if c.says == "" {
				if status != 200 {
					t.Error(status, body)
				}
				return
			}
			if status != 409 || !strings.Contains(body, "TARGET_BUSY") || !strings.Contains(body, c.says) || len(g.sent()) != 0 {
				t.Errorf("%d %s, sent %v", status, body, g.sent())
			}
			if status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`); status != 200 {
				t.Error("use-off takes no way of a release away:", status, body)
			}
		})
	}
}

// volume is the work volume of a release on the lab, purged is when its owner was done with it.
func (s *maintenanceSuite) volume(workKey, purged string) {
	s.t.Helper()
	s.env.Idp.GrantBearer(mtRelBearer, "dev-qits-release", "qits:system")
	s.sql(`update target set max_release_memory = 8192 where id = $1`, s.lab)
	if status, body := s.rawCall(mtRelBearer, "PUT", "/system/api/work-volumes/"+workKey+"?targetId="+s.lab+"&force=true", ""); status != 201 {
		s.t.Fatal(status, body)
	}
	s.sql(`update work_volume set purge_requested_at=`+purged+` where work_key=$1`, workKey)
}

func TestAPauseNamesTheWorkspacesThatLoseTheTunnel(t *testing.T) {
	s := nodesLab(t)
	s.runningOnLab("17")
	s.maintain(time.Hour)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
	})
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":15,"reason":"x"}`)
	if status != 200 || !strings.Contains(body, `"cutOff":["17"]`) {
		t.Error(status, body)
	}
	if rows := s.audit("DOCKER_TUNNEL_PAUSE"); len(rows) != 2 || !strings.Contains(rows[0].args, `"cutOff": ["17"]`) {
		t.Errorf("the audit has %+v", rows)
	}
}

func TestAnAnswerThatComesAfterTheDoorHasGivenUpIsInTheAudit(t *testing.T) {
	s := nodesLab(t)
	s.maintain(time.Hour)
	s.env.Targets.DockerManager().NodeModeWait = 50 * time.Millisecond
	told := make(chan struct{})
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		<-told
		return dockerResult(req, "OK", `{"backAt":"2026-12-27T20:15:00Z"}`)
	})
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/tunnel-pause", `{"minutes":15,"reason":"x"}`)
	if status != 504 {
		t.Fatal(status, body)
	}
	close(told)
	var rows []auditRow
	for end := time.Now().Add(5 * time.Second); len(rows) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		rows = s.audit("DOCKER_TUNNEL_PAUSE")
	}
	if len(rows) != 3 || rows[1].outcome != "DOCKER_TIMEOUT" || rows[2].outcome != "OK" || rows[2].actor != "alice" || !strings.Contains(rows[2].detail, "2026-12-27T20:15:00Z") {
		t.Errorf("the audit has %+v", rows)
	}
}

func TestAMachineIsNotAskedWithoutItsRowInTheAudit(t *testing.T) {
	s := nodesLab(t)
	s.sql(`alter table target_audit add constraint full_disk check (outcome <> 'ASKED') not valid`)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{"said":"done"}`) })
	if status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`); status != 500 || len(g.sent()) != 0 {
		t.Errorf("%d %s, sent %v", status, body, g.sent())
	}
}
