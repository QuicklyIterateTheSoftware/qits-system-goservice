package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-golib/protocol/goldenframes"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// qits-4807: the socket takes every golden frame a runner sends, and ignores exactly the types this
// service sends itself or nobody does. A new frame type of the runners lands among the ignored.
func TestTheSocketTakesEveryGoldenFrameARunnerSends(t *testing.T) {
	var logged bytes.Buffer
	reg := NewRegistry(time.Minute, 0, 0, nil, nil)
	h := NewSocketHandler(reg, NewHealthManager(reg, 0), NewDockerManager(reg, 0), NewExecManager(reg, 0), NewImageBuildManager(reg, 0), NewSignInManager(reg, 0),
		&portCallbacks{registry: reg}, slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	var ignored []string
	for _, name := range goldenframes.Names() {
		raw, err := goldenframes.Frame(name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := protocol.DecodeEnvelope(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		logged.Reset()
		h.dispatch(context.Background(), "t1", "c1", env)
		if logged.Len() == 0 {
			continue
		}
		var line struct{ Msg string }
		if err := json.Unmarshal(logged.Bytes(), &line); err != nil || line.Msg != "ignoring unknown runner frame type" {
			t.Errorf("%s: %s", name, logged.String())
		}
		if !slices.Contains(ignored, env.Type) {
			ignored = append(ignored, env.Type)
		}
	}
	slices.Sort(ignored)
	want := []string{
		protocol.TypeAck, protocol.TypeDocker, protocol.TypeEstate, protocol.TypeExec, protocol.TypeHealthCheck,
		protocol.TypeProbeLogin, protocol.TypeQuarantined, protocol.TypeReinstated, protocol.TypeRetire,
		protocol.TypeSignIn, protocol.TypeSignInCancel, protocol.TypeSignInCode, protocol.TypeUpgrade, protocol.TypeImageBuild,
		// The runners' vocabulary has them and no target runner sends them.
		"backlog", "nothing", "reserve",
		// Not here yet: qits-5338.
		"image-build", "image-build-result",
	}
	slices.Sort(want)
	if !slices.Equal(ignored, want) {
		t.Fatalf("ignored frame types\n%v\nwant\n%v", ignored, want)
	}
}
