package runner

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-golib/protocol/goldenframes"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// qits-4817: before qits-4811 isTerminalSignIn did not know EXPIRED and no golden-driven test would
// have caught it. The golden EXPIRED frame, fed through the socket, must settle the sign-in and free
// the target.
func TestTheGoldenExpiredSignInProgressSettlesTheSignIn(t *testing.T) {
	reg := NewRegistry(time.Minute, 0, 0, nil, nil)
	m := NewSignInManager(reg, time.Minute)
	portGreeted(reg, "t1", "c", "c1", "v")
	h := NewSocketHandler(reg, NewHealthManager(reg, 0), NewDockerManager(reg, 0), NewExecManager(reg, 0), m,
		&portCallbacks{registry: reg}, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	v, err := m.Start("t1", "claude")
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
	if again, err := m.Start("t1", "claude"); err != nil || again.SignInID == v.SignInID {
		t.Fatalf("an expired sign-in must not hold the target: %+v, %v", again, err)
	}
}
