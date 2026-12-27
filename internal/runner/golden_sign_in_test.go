package runner

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-golib/protocol/goldenframes"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// qits-4817: before qits-4811 isTerminalSignIn did not know EXPIRED and no golden-driven test would
// have caught it. The golden EXPIRED frame, fed through the socket, must settle the sign-in and free
// the target.
func TestTheGoldenExpiredSignInProgressSettlesTheSignIn(t *testing.T) {
	reg := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(reg, time.Minute)
	portGreeted(reg, "t1", "c", "c1", "v")
	h := NewSocketHandler(reg, NewHealthManager(reg, 0), NewDockerManager(reg, 0), NewExecManager(reg, 0), NewImageBuildManager(reg, 0), m,
		&portCallbacks{registry: reg}, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	v, err := m.Start("t1", "claude", false)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	raw, err := goldenframes.Frame("sign-in-progress-expired")
	if err != nil {
		t.Fatal(err)
	}
	// The golden's signInId is fixed and Start mints its own; every other member stays the golden's.
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	frame["signInId"] = v.SignInID
	raw, err = json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	env, err := protocol.DecodeEnvelope(raw)
	if err != nil {
		t.Fatal(err)
	}
	h.dispatch(context.Background(), "t1", "c1", env)

	got, err := m.Get("t1", v.SignInID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "EXPIRED" || got.Detail == nil || *got.Detail != "nobody finished the sign-in in time" {
		t.Fatalf("after the golden EXPIRED frame: %+v", got)
	}
	if again, err := m.Start("t1", "claude", false); err != nil || again.SignInID == v.SignInID {
		t.Fatalf("an expired sign-in must not hold the target: %+v, %v", again, err)
	}
}

// qits-4997: a renewal goes only to a runner that said renewsSignIn. An older one would ignore renew
// and report the present login SUCCEEDED, so it gets no frame and nothing holds the target.
func TestARenewalGoesOnlyToARunnerThatCanRenew(t *testing.T) {
	const target = "0b9c7a3e-5d1f-4e2a-9b8c-7d6e5f4a3b2c"
	reg := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(reg, time.Minute)

	_, err := m.Start(target, "claude", true)
	wantSysErr(t, err, http.StatusConflict, syserr.TargetOffline)

	old := portGreeted(reg, target, "c", "c1", "v")
	_, err = m.Start(target, "claude", true)
	wantSysErr(t, err, http.StatusConflict, syserr.RunnerCannotRenew)
	// The landing page takes the first UUID of a conflict for a running sign-in's.
	if msg := syserr.MessageOf(err); regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-`).MatchString(msg) {
		t.Errorf("the refusal names an id: %q", msg)
	}
	if f := old.last(); f != nil {
		t.Fatalf("a runner that cannot renew got %v", f)
	}
	if len(m.sessions) != 0 || len(m.active) != 0 {
		t.Fatalf("the refusal left %d sign-ins, %d active", len(m.sessions), len(m.active))
	}
	if reg.RenewsSignIn(target) {
		t.Error("a runner without the capability renews")
	}
	// A plain sign-in still runs there, without the member.
	v, err := m.Start(target, "claude", false)
	if err != nil {
		t.Fatalf("a plain sign-in: %v", err)
	}
	if _, has := old.last()["renew"]; has {
		t.Errorf("a plain sign-in carries renew: %v", old.last())
	}
	if _, err := m.Cancel(target, v.SignInID); err != nil {
		t.Fatal(err)
	}

	// The upgraded runner takes over, and the capability is read from its session.
	s := newPortSender("c2")
	reg.Register(target, "c", s)
	reg.MarkGreeted(context.Background(), "c2", "v2", map[string]any{"renewsSignIn": true}, "")
	reg.Unregister(context.Background(), "c1")
	if !reg.RenewsSignIn(target) {
		t.Error("a runner with the capability does not renew")
	}
	v, err = m.Start(target, "claude", true)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if f := s.last(); f["type"] != protocol.TypeSignIn || f["signInId"] != v.SignInID || f["renew"] != true {
		t.Fatalf("frame = %v", f)
	}
}
