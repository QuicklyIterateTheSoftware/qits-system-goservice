package server_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// qits-4232: every install line goes through qits-onboarding. A declare and a rotation mint a
// TARGET token there (with the target already stored, as qits-onboarding asks qits-system whether
// it exists), keep its id, and pipe the public one-line script with the token in front of the
// runner's four values. A rotation revokes the previous line's token first; a decommission revokes
// it too. qits-onboarding out of reach is 503 onboarding-unavailable, and the target stays declared.

func (s *maintenanceSuite) onboardingTokenID(targetID string) string {
	s.t.Helper()
	var id *string
	if err := s.env.Pool.QueryRow(context.Background(),
		`select onboarding_token_id::text from target where id = $1`, targetID).Scan(&id); err != nil {
		s.t.Fatalf("read onboarding_token_id of %s: %v", targetID, err)
	}
	if id == nil {
		return ""
	}
	return *id
}

func (s *maintenanceSuite) registrationTokenID(targetID string) string {
	s.t.Helper()
	var id *string
	if err := s.env.Pool.QueryRow(context.Background(),
		`select registration_token_id from target where id = $1`, targetID).Scan(&id); err != nil {
		s.t.Fatalf("read registration_token_id of %s: %v", targetID, err)
	}
	if id == nil {
		return ""
	}
	return *id
}

func onboardingSuiteToken(n int) string { return testkit.SuiteToken(n) }

func TestDeclareMintsAnOnboardingTokenAndTheLineGoesThroughOnboarding(t *testing.T) {
	s := connectedLab(t)
	stored := false
	s.env.Onboarding.CheckTarget = func(id string) bool {
		_, err := s.env.Q.GetTarget(context.Background(), id)
		stored = err == nil
		return stored
	}

	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge","slots":2}`)
	s.expect(status, 201, body)
	id := at(body, "target.id").(string)
	if !stored {
		t.Fatal("qits-onboarding was asked to mint before the target was stored")
	}

	mints := s.env.Onboarding.Mints()
	if len(mints) != 1 {
		t.Fatalf("mints = %v, want one", mints)
	}
	for k, v := range map[string]string{"kind": "TARGET", "label": "edge", "targetId": id, "ttl": "168h"} {
		if fmt.Sprint(mints[0][k]) != v {
			t.Errorf("mint %s = %v, want %s", k, mints[0][k], v)
		}
	}

	want := "curl -fsSL -H 'Qits-Key: " + testkit.SuiteTokenKey + "' https://public.qits.wohlben.eu/onboarding | sudo env QITS_ONBOARDING_TOKEN='" + onboardingSuiteToken(1) + "'" +
		" QITS_SYSTEM_RUNNER_URL='https://system.qits.wohlben.eu' QITS_SYSTEM_RUNNER_ID='" + id + "'" +
		" QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='" + at(body, "registrationToken").(string) + "' QITS_SYSTEM_RUNNER_SLOTS='2' sh"
	s.want(body, "installLine", want)

	tokID := s.onboardingTokenID(id)
	tok, ok := s.env.Onboarding.Token(tokID)
	if !ok || tok.TargetID != id || tok.Token != onboardingSuiteToken(1) {
		t.Fatalf("stored onboarding_token_id %q is not the minted token (%+v, %v)", tokID, tok, ok)
	}
}

func TestRotationRevokesThePreviousOnboardingTokenAndMintsANewOne(t *testing.T) {
	s := connectedLab(t)
	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`)
	s.expect(status, 201, body)
	id := at(body, "target.id").(string)
	first := s.onboardingTokenID(id)

	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+id+"/registration-token", "")
	s.expect(status, 200, body)
	second := s.onboardingTokenID(id)
	if second == "" || second == first {
		t.Fatalf("onboarding_token_id after rotation = %q, first was %q", second, first)
	}
	if got := s.env.Onboarding.Revoked(); len(got) != 1 || got[0] != first {
		t.Fatalf("revoked = %v, want [%s]", got, first)
	}
	if line := at(body, "installLine").(string); !strings.Contains(line, "QITS_ONBOARDING_TOKEN='"+onboardingSuiteToken(2)+"'") {
		t.Fatalf("the rotated line does not carry the new token: %s", line)
	}

	// The node redeemed the line's token: revoking it answers 409 not-active, which is fine.
	s.env.Onboarding.Spend(second)
	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+id+"/registration-token", "")
	s.expect(status, 200, body)
	if third := s.onboardingTokenID(id); third == second || third == "" {
		t.Fatalf("onboarding_token_id after the second rotation = %q", third)
	}
}

func TestDeclareWhileOnboardingIsDownAnswers503AndTheTargetStaysDeclared(t *testing.T) {
	s := connectedLab(t)
	s.env.Onboarding.SetDown(true)

	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`)
	s.expect(status, 503, body)
	s.want(body, "error", "onboarding-unavailable")
	s.want(body, "code", "ONBOARDING_UNAVAILABLE")
	if _, has := body["installLine"]; has {
		t.Fatalf("a 503 carried an install line: %v", body)
	}

	status, list, arr := s.call(s.alice, "GET", "/system/api/targets", "")
	s.expect(status, 200, list)
	var id string
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok && m["name"] == "edge" {
			id = m["id"].(string)
		}
	}
	if id == "" {
		t.Fatalf("target edge is not declared after the 503: %v", arr)
	}
	if got := s.onboardingTokenID(id); got != "" {
		t.Fatalf("onboarding_token_id = %q with no token minted", got)
	}

	// Rotating once onboarding is back gives the line.
	s.env.Onboarding.SetDown(false)
	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+id+"/registration-token", "")
	s.expect(status, 200, body)
	if line := at(body, "installLine").(string); !strings.HasPrefix(line, "curl -fsSL -H 'Qits-Key: qk1.") || !strings.Contains(line, "' https://public.qits.wohlben.eu/onboarding | sudo env QITS_ONBOARDING_TOKEN=") {
		t.Fatalf("line after recovery: %s", line)
	}
	if s.onboardingTokenID(id) == "" {
		t.Fatal("no onboarding_token_id stored after the rotation")
	}
}

func TestRotationWhileOnboardingIsDownAnswers503AndKeepsTheRegistrationToken(t *testing.T) {
	s := connectedLab(t)
	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`)
	s.expect(status, 201, body)
	id := at(body, "target.id").(string)
	regBefore, onbBefore := s.registrationTokenID(id), s.onboardingTokenID(id)

	s.env.Onboarding.SetDown(true)
	status, body, _ = s.call(s.alice, "POST", "/system/api/targets/"+id+"/registration-token", "")
	s.expect(status, 503, body)
	s.want(body, "error", "onboarding-unavailable")
	if got := s.registrationTokenID(id); got != regBefore {
		t.Errorf("registration_token_id = %q after a refused rotation, want %q", got, regBefore)
	}
	if got := s.onboardingTokenID(id); got != onbBefore {
		t.Errorf("onboarding_token_id = %q after a refused rotation, want %q", got, onbBefore)
	}
}

func TestDecommissionRevokesTheOnboardingToken(t *testing.T) {
	s := connectedLab(t)
	status, body, _ := s.call(s.alice, "POST", "/system/api/targets", `{"name":"edge"}`)
	s.expect(status, 201, body)
	id := at(body, "target.id").(string)
	tok := s.onboardingTokenID(id)

	status, body, _ = s.call(s.alice, "DELETE", "/system/api/targets/"+id, "")
	if status != 204 && status != 200 {
		t.Fatalf("delete status = %d; body = %v", status, body)
	}
	if got := s.env.Onboarding.Revoked(); len(got) != 1 || got[0] != tok {
		t.Fatalf("revoked = %v, want [%s]", got, tok)
	}
}
