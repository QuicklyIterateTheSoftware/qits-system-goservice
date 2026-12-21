package syserr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConstructorsCarryStatusAndCode(t *testing.T) {
	cases := []struct {
		name   string
		err    *Error
		status int
		code   string
	}{
		{"New", New(418, "X", "m"), 418, "X"},
		{"BadRequest", BadRequest("m"), http.StatusBadRequest, ""},
		{"BadRequestCode", BadRequestCode(UnknownCapability, "m"), http.StatusBadRequest, UnknownCapability},
		{"Forbidden", Forbidden(NotYourLease, "m"), http.StatusForbidden, NotYourLease},
		{"NotFound", NotFound("m"), http.StatusNotFound, ""},
		{"Conflict", Conflict(TargetBusy, "m"), http.StatusConflict, TargetBusy},
		{"TooManyRequests", TooManyRequests(TerminalLimitReached, "m"), http.StatusTooManyRequests, TerminalLimitReached},
		{"BadGateway", BadGateway(CommissionFailed, "m"), http.StatusBadGateway, CommissionFailed},
		{"ServiceUnavailable", ServiceUnavailable(DockerUnavailable, "m"), http.StatusServiceUnavailable, DockerUnavailable},
		{"GatewayTimeout", GatewayTimeout(RunnerTimeout, "m"), http.StatusGatewayTimeout, RunnerTimeout},
		{"Onboarding", OnboardingUnavailableError("m"), http.StatusServiceUnavailable, OnboardingUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.err.Status != c.status || c.err.Code != c.code || c.err.Message != "m" {
				t.Fatalf("got %+v", c.err)
			}
		})
	}
}

func TestErrorStringPrefixesTheCode(t *testing.T) {
	if got := Conflict(TargetBusy, "busy").Error(); got != "TARGET_BUSY: busy" {
		t.Fatalf("got %q", got)
	}
	if got := NotFound("gone").Error(); got != "gone" {
		t.Fatalf("got %q", got)
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func TestWriteErrorWireShapes(t *testing.T) {
	t.Run("refusal with code", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, Conflict(TargetBusy, "the target is busy"))
		if rec.Code != http.StatusConflict {
			t.Fatalf("status %d", rec.Code)
		}
		m := decode(t, rec)
		if m["code"] != TargetBusy || m["message"] != "the target is busy" {
			t.Fatalf("body %v", m)
		}
		if _, ok := m["error"]; ok {
			t.Fatalf("an untagged refusal must omit error: %v", m)
		}
	})
	t.Run("tagged onboarding refusal", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, OnboardingUnavailableError("down"))
		m := decode(t, rec)
		if rec.Code != 503 || m["code"] != OnboardingUnavailable || m["error"] != "onboarding-unavailable" {
			t.Fatalf("got %d %v", rec.Code, m)
		}
	})
	t.Run("wrapped refusal is unwrapped", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, fmt.Errorf("ctx: %w", NotFound("no such node")))
		m := decode(t, rec)
		if rec.Code != 404 || m["message"] != "no such node" {
			t.Fatalf("got %d %v", rec.Code, m)
		}
		if _, ok := m["code"]; ok {
			t.Fatalf("empty code must be omitted: %v", m)
		}
	})
	t.Run("plain error is a 500", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, errors.New("boom"))
		m := decode(t, rec)
		if rec.Code != 500 || m["message"] != "boom" || len(m) != 1 {
			t.Fatalf("got %d %v", rec.Code, m)
		}
	})
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusCreated, map[string]int{"n": 3})
	if rec.Code != 201 {
		t.Fatalf("status %d", rec.Code)
	}
	if m := decode(t, rec); m["n"] != float64(3) {
		t.Fatalf("body %v", m)
	}
}
