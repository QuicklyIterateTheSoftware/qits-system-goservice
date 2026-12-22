package server

import (
	"net/http/httptest"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/auth"
)

// Only a person's own token names a holder (qits-4754).
func TestHolderSubject(t *testing.T) {
	for name, c := range map[string]struct {
		claims auth.Claims
		want   string
	}{
		"a person":                 {auth.Claims{Subject: "bob", Groups: []string{"qits:admin"}}, "bob"},
		"a service":                {auth.Claims{Subject: "bob", Groups: []string{"qits:system"}}, ""},
		"an exchange for a person": {auth.Claims{Subject: "bob", Groups: []string{"qits:admin"}, Act: []byte(`{"sub":"x"}`)}, ""},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r = r.WithContext(auth.WithClaims(r.Context(), &c.claims))
		if got := holderSubject(r); got != c.want {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
	}
}
