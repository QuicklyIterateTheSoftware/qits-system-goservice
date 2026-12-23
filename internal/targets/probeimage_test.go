package targets_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// qits-4307: the login-probe image travelled only in the Ack of a runner's startup handshake, so
// a runner kept probing with, and protecting from its image sweep, a superseded workspace image
// until it reconnected. A moved probe image is now re-sent in an Ack on the open session.

type recordingSender struct {
	id     string
	mu     sync.Mutex
	frames []map[string]any
}

func (r *recordingSender) ID() string                  { return r.id }
func (r *recordingSender) Close(_ int, _ string) error { return nil }
func (r *recordingSender) IsOpen() bool                { return true }
func (r *recordingSender) Send(frame map[string]any) error {
	r.mu.Lock()
	r.frames = append(r.frames, frame)
	r.mu.Unlock()
	return nil
}

// acks answers the probe image of every Ack this session was sent, in order.
func (r *recordingSender) acks() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, f := range r.frames {
		if f["type"] == protocol.TypeAck {
			p, _ := f["probeImage"].(string)
			out = append(out, p)
		}
	}
	return out
}

const (
	probeOld = "registry.qits.wohlben.eu/qits/workspace:2026.1220.152517"
	probeNew = "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722"
)

// probeTarget declares a target and greets one session on it, which nothing has acked yet.
func probeTarget(t *testing.T, ctx context.Context, q *store.Queries, connect func(tid, client string, s *recordingSender)) (string, *recordingSender) {
	t.Helper()
	id := ids.New().String()
	now := time.Now().UTC()
	if _, err := q.CreateTarget(ctx, store.CreateTargetParams{
		ID: id, Name: "probe-" + id[:8], SlotsTotal: 4, SlotsReported: ptrInt32(4), CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("create target: %v", err)
	}
	client := "target-runner-client-" + id
	if _, err := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{ID: id, ClientID: &client, RegisteredAt: &now}); err != nil {
		t.Fatalf("register target: %v", err)
	}
	s := &recordingSender{id: "conn-" + ids.New().String()}
	connect(id, client, s)
	return id, s
}

func setWarm(t *testing.T, ctx context.Context, q *store.Queries, version string) {
	t.Helper()
	if _, err := q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: version,
		Image: "registry.qits.wohlben.eu/qits/workspace:" + version, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("upsert warm image: %v", err)
	}
}

func workspaceLease(t *testing.T, ctx context.Context, q *store.Queries, ref, image string, requested time.Time) {
	t.Helper()
	if _, err := q.CreateLease(ctx, store.CreateLeaseParams{
		ID: ids.New().String(), SlotType: "WORKSPACE", OwnerApp: "qits-workspaces", OwnerRef: ref,
		State: "QUEUED", RequestedAt: requested,
		Spec:     []byte(`{"image":"` + image + `"}`),
		SpecHash: ptrStr("h-" + ref),
	}); err != nil {
		t.Fatalf("create lease: %v", err)
	}
}

// The live failure of the first fix (2026-12-21): a long-running workspace on a superseded image,
// requested after every other live lease, pinned the probe image for the whole estate. The probe
// follows the warm workspace image instead, whatever the newest live lease runs.
func TestALongRunningOlderLeaseNoLongerDecidesTheProbeImage(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	workspaceLease(t, ctx, q, "ws-1000089", probeOld, time.Now().UTC())
	setWarm(t, ctx, q, "2026.1220.194722")
	tid, sender := probeTarget(t, ctx, q, connect)
	svc.SendAck(ctx, tid)
	if got := sender.acks(); len(got) != 1 || got[0] != probeNew {
		t.Fatalf("handshake Acks = %v, want one naming the warm image %s, not the lease's %s", got, probeNew, probeOld)
	}
	svc.EstateTick(ctx)
	if got := sender.acks(); len(got) != 1 {
		t.Fatalf("Acks after a tick = %v; the older lease must not move the probe image back", got)
	}
}

// Criteria 1 and 3: a warm workspace image move reaches the connected runner as its probe image in
// a re-sent Ack on the same session, without a reconnect, though the newest live lease still runs
// the old image; and only once.
func TestAWarmImageMoveIsSentAsTheProbeImageWithoutAReconnect(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	setWarm(t, ctx, q, "2026.1220.152517")
	workspaceLease(t, ctx, q, "ws-1", probeOld, time.Now().UTC())
	tid, sender := probeTarget(t, ctx, q, connect)
	svc.SendAck(ctx, tid) // the startup handshake's Ack
	if got := sender.acks(); len(got) != 1 || got[0] != probeOld {
		t.Fatalf("handshake Acks = %v, want one naming %s", got, probeOld)
	}

	// Nothing moved: no Ack is re-sent.
	svc.EstateTick(ctx)
	if got := sender.acks(); len(got) != 1 {
		t.Fatalf("Acks after an unmoved tick = %v, want only the handshake's", got)
	}

	// The warm image moves (written directly, as a pending release flushed elsewhere would): the
	// next estate tick re-sends the Ack naming it, on the same session.
	setWarm(t, ctx, q, "2026.1220.194722")
	svc.EstateTick(ctx)
	got := sender.acks()
	if len(got) != 2 || got[1] != probeNew {
		t.Fatalf("Acks after the warm move = %v, want a second naming %s", got, probeNew)
	}
	if svc.Registry().AnyGreeted(tid).Sender != sender {
		t.Fatalf("the runner was sent the new probe image on another session")
	}

	// Already told: the next tick sends nothing more.
	if n := svc.RefreshProbeImages(ctx); n != 0 {
		t.Fatalf("RefreshProbeImages re-sent %d Acks for an unmoved probe image", n)
	}
}

// With no warm image yet, the probe falls back to the newest live lease's image, and moves with it.
func TestWithNoWarmImageTheNewestLeaseDecidesTheProbeImage(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	now := time.Now().UTC()
	workspaceLease(t, ctx, q, "ws-1", probeOld, now.Add(-time.Hour))
	tid, sender := probeTarget(t, ctx, q, connect)
	svc.SendAck(ctx, tid)
	if got := sender.acks(); len(got) != 1 || got[0] != probeOld {
		t.Fatalf("handshake Acks = %v, want one naming the lease image %s", got, probeOld)
	}
	workspaceLease(t, ctx, q, "ws-2", probeNew, now)
	svc.EstateTick(ctx)
	if got := sender.acks(); len(got) != 2 || got[1] != probeNew {
		t.Fatalf("Acks after a newer lease = %v, want a second naming %s", got, probeNew)
	}
}

// Criterion 2's server half: a warm workspace release moves the probe image off the superseded one
// at once, so the runner's next Ack no longer names, and so no longer protects, the old image.
func TestAWarmWorkspaceReleaseMovesTheProbeImageAtOnce(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	setWarm(t, ctx, q, "2026.1220.152517")
	tid, sender := probeTarget(t, ctx, q, connect)
	svc.SendAck(ctx, tid)

	if err := svc.OnSoftwareRelease(ctx, "qits/workspace", "2026.1220.194722", nil); err != nil {
		t.Fatalf("software release: %v", err)
	}
	got := sender.acks()
	if len(got) != 2 || got[1] != probeNew {
		t.Fatalf("Acks after the warm release = %v, want a second naming %s", got, probeNew)
	}
	var last map[string]any
	for _, f := range sender.frames {
		if f["type"] == protocol.TypeAck {
			last = f
		}
	}
	if adopted, ok := last[protocol.AdoptedField]; ok {
		t.Fatalf("the re-sent Ack names adopted leases %v; it must adopt nothing", adopted)
	}
}

// A session still between its Hello and the Ack answering it is left alone: only that Ack carries
// the adopted leases, and a re-sent one first would make the runner drop what it carried.
func TestASessionNotYetAckedIsNotSentTheProbeImage(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	setWarm(t, ctx, q, "2026.1220.152517")
	_, sender := probeTarget(t, ctx, q, connect)

	setWarm(t, ctx, q, "2026.1220.194722")
	if n := svc.RefreshProbeImages(ctx); n != 0 {
		t.Fatalf("RefreshProbeImages sent %d Acks to an unacked session", n)
	}
	if got := sender.acks(); len(got) != 0 {
		t.Fatalf("an unacked session was sent Acks %v", got)
	}
}

// qits-4813: a platform no workspace image was released on yet names none, neither in the Ack nor
// to a person who starts a sign-in; its first release reaches the connected runner at once.
func TestWithoutAWorkspaceImageNoneIsNamedUntilTheFirstRelease(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	tid, sender := probeTarget(t, ctx, q, connect)
	svc.SendAck(ctx, tid)
	svc.EstateTick(ctx)
	if got := sender.acks(); len(got) != 1 || got[0] != "" {
		t.Fatalf("Acks without a workspace image = %q, want one naming none", got)
	}
	err := svc.RequireWorkspaceImage()
	var se *syserr.Error
	if !errors.As(err, &se) || se.Status != 409 || se.Code != syserr.NoWorkspaceImage || !strings.Contains(se.Message, "no workspace image yet") {
		t.Fatalf("a sign-in without a workspace image = %v, want 409 %s", err, syserr.NoWorkspaceImage)
	}

	if err := svc.OnSoftwareRelease(ctx, "qits/workspace", "2026.1220.194722", nil); err != nil {
		t.Fatalf("software release: %v", err)
	}
	if got := sender.acks(); len(got) != 2 || got[1] != probeNew {
		t.Fatalf("Acks after the first release = %q, want a second naming %s", got, probeNew)
	}
	if err := svc.RequireWorkspaceImage(); err != nil {
		t.Fatalf("a sign-in after the first release: %v", err)
	}
}
