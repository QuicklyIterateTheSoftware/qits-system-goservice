package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// nodesLab is a connected target whose runner knows the nodeModes capability of nodes-15.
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

func TestTheUseOffIsAskedOfTheRunnerAndLeavesTwoRows(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	var before []auditRow
	g.install(s, func(req map[string]any) map[string]any {
		before = s.audit("DOCKER_USE_OFF")
		return dockerResult(req, "OK", `{"said":"the routes are gone"}`)
	})
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"a trial"}`)
	if status != 200 || !strings.Contains(body, "the routes are gone") {
		t.Fatal(status, body)
	}
	sent := g.sent()
	if len(sent) != 1 || sent[0]["op"] != "USE_OFF" || sent[0]["minutes"] != nil || strings.Contains(asJSON(sent[0]), "a trial") {
		t.Fatal("the runner was sent", sent)
	}
	if len(before) != 1 || before[0].outcome != "ASKED" || before[0].actor != "alice" || before[0].args != `{"reason": "a trial"}` {
		t.Errorf("before the machine was asked the audit had %+v", before)
	}
	if rows := s.audit("DOCKER_USE_OFF"); len(rows) != 2 || rows[0].outcome != "ASKED" || rows[1].outcome != "OK" {
		t.Errorf("the audit has %+v", rows)
	}
}

func TestWhatTheMachineRefusesOrCannotDoIsSaid(t *testing.T) {
	s := nodesLab(t)
	for answer, want := range map[string]int{"REFUSED": 409, "FAILED": 502, "OK": 502} {
		g := &gcRunner{}
		g.install(s, func(req map[string]any) map[string]any {
			r := dockerResult(req, answer, "")
			r["stderr"] = "nodes-agent is being replaced"
			return r
		})
		status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`)
		if status != want || answer != "OK" && !strings.Contains(body, "nodes-agent is being replaced") || answer == "REFUSED" && !strings.Contains(body, "NODE_REFUSED") {
			t.Errorf("%s: %d %s", answer, status, body)
		}
	}
}

func TestAUseOffHasAReason(t *testing.T) {
	s := nodesLab(t)
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any { return dockerResult(req, "OK", `{}`) })
	for _, body := range []string{`{}`, `{"reason":" "}`, `{"reason":"a\nb"}`, `{"reason":"` + strings.Repeat("x", 201) + `"}`} {
		if status, answer := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", body); status != 400 {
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

// The call may cut off the very caller that asks for it.
func TestTheOutcomeIsKeptWhenTheCallerIsCutOff(t *testing.T) {
	s := nodesLab(t)
	ctx, cut := context.WithCancel(context.Background())
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		cut()
		time.Sleep(200 * time.Millisecond)
		return dockerResult(req, "OK", `{"said":"done"}`)
	})
	req, err := http.NewRequestWithContext(ctx, "POST", s.env.URL+"/system/api/targets/lab/use-off", strings.NewReader(`{"reason":"x"}`))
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
		rows := s.audit("DOCKER_USE_OFF")
		if len(rows) == 2 && rows[1].outcome == "OK" {
			return
		}
		if len(rows) > 1 || time.Now().After(end) {
			t.Fatalf("the audit has %+v", rows)
		}
	}
}

func TestAnAnswerThatComesAfterTheDoorHasGivenUpIsInTheAudit(t *testing.T) {
	s := nodesLab(t)
	s.env.Targets.DockerManager().NodeModeWait = 50 * time.Millisecond
	told := make(chan struct{})
	g := &gcRunner{}
	g.install(s, func(req map[string]any) map[string]any {
		<-told
		return dockerResult(req, "OK", `{"said":"the routes are gone"}`)
	})
	status, body := s.rawCall(s.alice, "POST", "/system/api/targets/lab/use-off", `{"reason":"x"}`)
	if status != 504 {
		t.Fatal(status, body)
	}
	close(told)
	var rows []auditRow
	for end := time.Now().Add(5 * time.Second); len(rows) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		rows = s.audit("DOCKER_USE_OFF")
	}
	if len(rows) != 3 || rows[1].outcome != "DOCKER_TIMEOUT" || rows[2].outcome != "OK" || rows[2].actor != "alice" || !strings.Contains(rows[2].detail, "the routes are gone") {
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
