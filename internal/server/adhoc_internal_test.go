package server

import (
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"qits.wohlben.eu/qits-integrations-golib/auth"
)

// Only the token a person got by signing in names a holder (qits-4754).
func TestHolderSubject(t *testing.T) {
	bob := jwt.RegisteredClaims{Subject: "bob"}
	admin := []string{"qits:admin"}
	for name, c := range map[string]struct {
		claims *auth.Claims
		want   string
	}{
		"a person":                 {&auth.Claims{RegisteredClaims: bob, Groups: admin, CredentialType: "cli"}, "bob"},
		"a person without a sub":   {&auth.Claims{Groups: admin, CredentialType: "cli"}, ""},
		"a git credential":         {&auth.Claims{RegisteredClaims: bob, Groups: admin, CredentialType: "workstation"}, ""},
		"no credential type":       {&auth.Claims{RegisteredClaims: bob, Groups: admin}, ""},
		"an agent or desk":         {&auth.Claims{RegisteredClaims: bob, Groups: admin, CredentialType: "cli", ContextKind: "desk"}, ""},
		"an exchange for a person": {&auth.Claims{RegisteredClaims: bob, Groups: admin, CredentialType: "cli", Act: []byte(`{"sub":"x"}`)}, ""},
		"a service":                {&auth.Claims{RegisteredClaims: bob, Groups: []string{"qits:system"}, CredentialType: "cli"}, ""},
		"headers without a token":  {nil, ""},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("X-Qits-User", "bob")
		if c.claims != nil {
			r = r.WithContext(auth.WithClaims(r.Context(), c.claims))
		}
		if got := holderSubject(r); got != c.want {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
	}
}
