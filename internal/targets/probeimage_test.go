package targets_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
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

// Criteria 1 and 3: a new workspace launch pin reaches the connected runner as its probe image in
// a re-sent Ack on the same session, at the next estate tick, without a reconnect; and only once.
func TestANewWorkspacePinIsSentAsTheProbeImageWithoutAReconnect(t *testing.T) {
	ctx := context.Background()
	svc, q := newWarmService(t)
	reg := svc.Registry()
	connect := func(tid, client string, s *recordingSender) {
		reg.Register(tid, client, s)
		reg.MarkGreeted(ctx, s.id, "2026.1220.172648", nil, "")
	}
	setWarm(t, ctx, q, "2026.1220.152517")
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

	// A workspace lease pins the new image: the next estate tick re-sends the Ack naming it.
	if _, err := q.CreateLease(ctx, store.CreateLeaseParams{
		ID: ids.New().String(), SlotType: "WORKSPACE", OwnerApp: "qits-workspaces", OwnerRef: "ws-1",
		State: "QUEUED", RequestedAt: time.Now().UTC(),
		Spec:     []byte(`{"image":"` + probeNew + `"}`),
		SpecHash: ptrStr("h-ws-1"),
	}); err != nil {
		t.Fatalf("create lease: %v", err)
	}
	svc.EstateTick(ctx)
	got := sender.acks()
	if len(got) != 2 || got[1] != probeNew {
		t.Fatalf("Acks after the pin = %v, want a second naming %s", got, probeNew)
	}
	if svc.Registry().AnyGreeted(tid).Sender != sender {
		t.Fatalf("the runner was sent the new probe image on another session")
	}

	// Already told: the next tick sends nothing more.
	if n := svc.RefreshProbeImages(ctx); n != 0 {
		t.Fatalf("RefreshProbeImages re-sent %d Acks for an unmoved probe image", n)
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
