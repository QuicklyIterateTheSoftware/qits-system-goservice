package server_test

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var lineCurl = regexp.MustCompile(`^curl -fsSL --connect-timeout 15 --speed-limit 1 --speed-time 30 -H 'Authorization: (Bearer [^']+)' https://system\.qits\.wohlben\.eu(/[^ ]+) \| sudo env (.*) sh$`)

// loads runs the curl of an install line against the suite's service, and answers the rest of the line.
func (s *maintenanceSuite) loads(line string) string {
	s.t.Helper()
	parts := lineCurl.FindStringSubmatch(line)
	if parts == nil {
		s.t.Fatalf("the line does not load a script from qits-system: %s", line)
	}
	// The fake identity provider gives its tokens no roles; the real one gives a registration token this.
	s.env.Idp.GrantBearer(strings.TrimPrefix(parts[1], "Bearer "), "a-registration", "qits:target-runner-registration")
	req, err := http.NewRequest(http.MethodGet, s.env.URL+parts[2], nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", parts[1])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	script, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(script), "#!/bin/sh\n") {
		s.t.Fatalf("the line's own token loads no script: %d %.200s", resp.StatusCode, script)
	}
	return parts[3]
}

// qits-5481: declaring a target and renewing its token need nobody but the identity provider, and the
// line loads the script with the token it carries.
func TestTheInstallLineLoadsTheScriptWithItsOwnToken(t *testing.T) {
	s := connectedLab(t)
	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge","slots":2}`)
	s.expect(status, 201, body)
	id, token := pstr(body, "target.id"), pstr(body, "registrationToken")
	values := func(token string) string {
		return "QITS_SYSTEM_RUNNER_URL='https://system.qits.wohlben.eu' QITS_SYSTEM_RUNNER_ID='" + id +
			"' QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='" + token + "' QITS_SYSTEM_RUNNER_SLOTS='2'"
	}
	if got := s.loads(pstr(body, "installLine")); got != values(token) {
		t.Errorf("values = %s", got)
	}

	// A target of before has the id of a token of qits-onboarding still. Nobody reads it.
	if _, err := s.env.Pool.Exec(context.Background(),
		`update target set onboarding_token_id = '00000000-0000-4000-9000-000000000001' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+id+"/registration-token", "")
	s.expect(status, 200, body)
	renewed := pstr(body, "registrationToken")
	if renewed == token || renewed == "" {
		t.Error("the rotation answered no new token")
	}
	if got := s.loads(pstr(body, "installLine")); got != values(renewed) {
		t.Errorf("values after the rotation = %s", got)
	}
	status, body, _ = s.call(s.alice, "DELETE", "/system/api/targets/"+id, "")
	if status != 204 && status != 200 {
		t.Fatalf("delete status = %d; body = %v", status, body)
	}
}
