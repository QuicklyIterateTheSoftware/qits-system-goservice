package runner

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

func TestRegistryGreetingConnectsAndAnnouncesOnce(t *testing.T) {
	ctx := context.Background()
	store := newPortDroppedStore()
	store.at["t1"] = time.Now().Add(-time.Hour)
	r := NewRegistry(time.Minute, 0, 0, store, nil)
	l := &portListener{}
	r.SetConnectionListener(l.fn)

	s := newPortSender("c1")
	r.Register("t1", "client-1", s)
	if r.Connected("t1") {
		t.Fatal("an ungreeted connection is serving")
	}
	if st, _, _ := r.ConnectionStateOf("t1"); st != apigen.TargetConnectionStateDisconnected {
		t.Fatalf("state before hello = %s", st)
	}

	caps := map[string]any{"kvm": true}
	got, retired := r.MarkGreeted(ctx, "c1", "2026.1", caps, "")
	if got == nil || !got.Greeted || got.RunnerVersion != "2026.1" || !reflect.DeepEqual(got.Capabilities, caps) || len(retired) != 0 {
		t.Fatalf("greeted = %+v, retired = %v", got, retired)
	}
	st, up, ver := r.ConnectionStateOf("t1")
	if st != apigen.TargetConnectionStateConnected || up != nil || ver == nil || *ver != "2026.1" {
		t.Fatalf("state = %s %v %v", st, up, ver)
	}
	if _, still := store.get("t1"); still || len(store.cleared) != 1 {
		t.Fatalf("a serving greeting did not clear dropped_at: %v %v", store.at, store.cleared)
	}
	if r.AbsentSince(ctx, "t1") != nil || !r.Present(ctx, "t1", time.Now()) {
		t.Fatal("a serving target reads as absent")
	}
	// Touching an existing connection changes no state and announces nothing.
	r.Touch("c1")
	r.Touch("no-such")
	want := []portAnnouncement{{target: "t1", connected: true, state: apigen.TargetConnectionStateConnected, version: "2026.1"}}
	if !reflect.DeepEqual(l.all(), want) {
		t.Fatalf("announcements = %+v, want %+v", l.all(), want)
	}
	if ids := r.ConnectedTargetIDs(); !reflect.DeepEqual(ids, []string{"t1"}) {
		t.Fatalf("connected = %v", ids)
	}
	if g, rt := r.MarkGreeted(ctx, "no-such", "v", nil, ""); g != nil || rt != nil {
		t.Fatal("an unknown connection was greeted")
	}
}

func TestRegistryTouchMovesLastHeard(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	s := r.Register("t1", "c", newPortSender("c1"))
	s.LastHeardAt = time.Unix(0, 0)
	r.Touch("c1")
	if time.Since(s.LastHeardAt) > time.Minute {
		t.Fatalf("lastHeardAt = %v", s.LastHeardAt)
	}
}

// A greeted connection of the same target hands over: the older serving one is named for
// retirement, and the new one serves.
func TestRegistryHandoverRetiresTheOlderServingConnection(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	portGreeted(r, "t1", "c", "old", "2026.1")
	fresh := newPortSender("new")
	r.Register("t1", "c", fresh)
	s, retired := r.MarkGreeted(ctx, "new", "2026.2", nil, "")
	if len(retired) != 1 || retired[0].Sender.ID() != "old" {
		t.Fatalf("retired = %v", retired)
	}
	if s.Sender.ID() != "new" || r.Serving("t1") == nil {
		t.Fatal("the new connection does not serve")
	}
}

// A runner that dials below the pin is greeted draining: the target is UPGRADING, not connected,
// and its dropped clock is not cleared by it.
func TestRegistryDrainingGreetingIsUpgrading(t *testing.T) {
	ctx := context.Background()
	store := newPortDroppedStore()
	dropped := time.Now().Add(-time.Hour).UTC()
	store.at["t1"] = dropped
	r := NewRegistry(time.Minute, 0, 0, store, nil)
	l := &portListener{}
	r.SetConnectionListener(l.fn)

	r.Register("t1", "c", newPortSender("c1"))
	r.MarkGreeted(ctx, "c1", "2020.1", nil, "2026.2")
	st, up, ver := r.ConnectionStateOf("t1")
	if st != apigen.TargetConnectionStateUpgrading || up == nil || *up != "2026.2" || ver == nil || *ver != "2020.1" {
		t.Fatalf("state = %s %v %v", st, up, ver)
	}
	if r.Connected("t1") || r.Serving("t1") != nil {
		t.Fatal("a draining runner serves")
	}
	if r.AnyGreeted("t1") == nil {
		t.Fatal("AnyGreeted misses the draining runner")
	}
	if _, ok := store.get("t1"); !ok || len(store.cleared) != 0 {
		t.Fatal("a draining greeting cleared dropped_at")
	}
	if ids := r.ConnectedTargetIDs(); len(ids) != 0 {
		t.Fatalf("connected = %v", ids)
	}
	if got := l.all(); len(got) != 1 || got[0].state != apigen.TargetConnectionStateUpgrading || got[0].connected || got[0].upgradingTo != "2026.2" {
		t.Fatalf("announcements = %+v", got)
	}
}

func TestRegistryMarkDrainingMovesAServingRunnerToUpgrading(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	l := &portListener{}
	r.SetConnectionListener(l.fn)
	portGreeted(r, "t1", "c", "c1", "2026.1")
	r.MarkDraining("c1", "2026.2")
	r.MarkDraining("no-such", "x")
	// The same state again announces nothing new.
	r.MarkDraining("c1", "2026.2")
	got := l.all()
	want := []portAnnouncement{
		{target: "t1", connected: true, state: apigen.TargetConnectionStateConnected, version: "2026.1"},
		{target: "t1", connected: false, state: apigen.TargetConnectionStateUpgrading, upgradingTo: "2026.2", version: "2026.1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("announcements = %+v\nwant %+v", got, want)
	}
}

// qits-4040: the last serving connection's drop starts the absent clock, in memory and in the
// store; a connection that never greeted, or one with a serving sibling, starts nothing.
func TestRegistryUnregisterRecordsTheDrop(t *testing.T) {
	ctx := context.Background()
	store := newPortDroppedStore()
	r := NewRegistry(time.Minute, 0, 0, store, nil)
	l := &portListener{}
	r.SetConnectionListener(l.fn)

	if tid, last := r.Unregister(ctx, "no-such"); tid != "" || last {
		t.Fatalf("unknown unregister = %q %v", tid, last)
	}

	r.Register("t1", "c", newPortSender("ungreeted"))
	portGreeted(r, "t1", "c", "a", "2026.1")
	portGreeted(r, "t1", "c", "b", "2026.1")
	if tid, last := r.Unregister(ctx, "ungreeted"); tid != "t1" || last {
		t.Fatalf("ungreeted unregister = %q %v", tid, last)
	}
	if _, last := r.Unregister(ctx, "a"); last {
		t.Fatal("a drop with a serving sibling was the last")
	}
	before := time.Now().UTC()
	if tid, last := r.Unregister(ctx, "b"); tid != "t1" || !last {
		t.Fatalf("last unregister = %q %v", tid, last)
	}
	at, ok := store.get("t1")
	if !ok || at.Before(before.Add(-time.Second)) {
		t.Fatalf("store dropped_at = %v %v", at, ok)
	}
	since := r.AbsentSince(ctx, "t1")
	if since == nil || !since.Equal(at) {
		t.Fatalf("absentSince = %v, want %v", since, at)
	}
	if !r.Present(ctx, "t1", at.Add(30*time.Second)) || r.Present(ctx, "t1", at.Add(2*time.Minute)) {
		t.Fatal("presence does not follow the reconnect grace")
	}
	if st, _, _ := r.ConnectionStateOf("t1"); st != apigen.TargetConnectionStateDisconnected {
		t.Fatalf("state = %s", st)
	}
	got := l.all()
	if last := got[len(got)-1]; last.state != apigen.TargetConnectionStateDisconnected || last.connected || last.version != "2026.1" {
		t.Fatalf("last announcement = %+v", last)
	}
	// A greeting clears the drop again.
	portGreeted(r, "t1", "c", "c", "2026.1")
	if _, ok := store.get("t1"); ok {
		t.Fatal("a reconnect left dropped_at in the store")
	}
}

// qits-4040: after a restart the absent clock is read back from the store; with nothing stored
// (or the store failing) it is the process start.
func TestRegistryAbsentSinceSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	store := newPortDroppedStore()
	dropped := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store.at["t1"] = dropped
	r := NewRegistry(time.Minute, 0, 0, store, nil)
	if got := r.AbsentSince(ctx, "t1"); got == nil || !got.Equal(dropped) {
		t.Fatalf("absentSince = %v", got)
	}
	// Now cached: a later store failure does not lose it.
	store.fail = true
	if got := r.AbsentSince(ctx, "t1"); got == nil || !got.Equal(dropped) {
		t.Fatalf("cached absentSince = %v", got)
	}
	if got := r.AbsentSince(ctx, "t2"); got == nil || !got.Equal(r.StartedAt()) {
		t.Fatalf("failing store absentSince = %v, want startedAt", got)
	}
	store.fail = false
	if got := r.AbsentSince(ctx, "never"); got == nil || !got.Equal(r.StartedAt()) {
		t.Fatalf("never-connected absentSince = %v", got)
	}
	noStore := NewRegistry(time.Minute, 0, 0, nil, nil)
	if got := noStore.AbsentSince(ctx, "t1"); got == nil || !got.Equal(noStore.StartedAt()) {
		t.Fatalf("storeless absentSince = %v", got)
	}
	if !noStore.Present(ctx, "t1", noStore.StartedAt().Add(time.Second)) {
		t.Fatal("a target within the grace of the process start is not present")
	}
}

// A failing store never fails a greeting or a drop; it is logged only.
func TestRegistryToleratesAFailingStore(t *testing.T) {
	ctx := context.Background()
	store := newPortDroppedStore()
	store.fail = true
	r := NewRegistry(time.Minute, 0, 0, store, nil)
	portGreeted(r, "t1", "c", "c1", "v")
	if !r.Connected("t1") {
		t.Fatal("greeting failed with the store")
	}
	if _, last := r.Unregister(ctx, "c1"); !last {
		t.Fatal("drop failed with the store")
	}
	if got := r.AbsentSince(ctx, "t1"); got == nil || got.Equal(r.StartedAt()) {
		t.Fatalf("the in-memory drop was lost: %v", got)
	}
}

func TestRegistrySendToServing(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	frame := protocol.BuildProbeLogin()
	if r.SendToServing("t1", frame, true) {
		t.Fatal("sent to a target with no runner")
	}
	draining := newPortSender("d")
	r.Register("t1", "c", draining)
	r.MarkGreeted(context.Background(), "d", "old", nil, "new")
	if r.SendToServing("t1", frame, false) {
		t.Fatal("sent to a draining runner without allowDraining")
	}
	if !r.SendToServing("t1", frame, true) || draining.last()["type"] != protocol.TypeProbeLogin {
		t.Fatal("allowDraining did not reach the draining runner")
	}
	serving := portGreeted(r, "t1", "c", "s", "new")
	if !r.SendToServing("t1", frame, true) || serving.last()["type"] != protocol.TypeProbeLogin {
		t.Fatal("serving runner not preferred")
	}
	serving.mu.Lock()
	serving.sendErr = errPortStore
	serving.mu.Unlock()
	if r.SendToServing("t1", frame, false) {
		t.Fatal("a failed send reported success")
	}
	// A closed connection serves nothing.
	_ = serving.Close(1000, "")
	_ = draining.Close(1000, "")
	if r.AnyGreeted("t1") != nil {
		t.Fatal("a closed connection is greeted")
	}
}

func TestRegistrySendAllReachesOnlyOpenGreetedConnections(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	a := portGreeted(r, "t1", "c", "a", "v")
	b := portGreeted(r, "t1", "c", "b", "v")
	ungreeted := newPortSender("u")
	r.Register("t1", "c", ungreeted)
	_ = b.Close(1000, "")
	r.SendAll("t1", protocol.BuildHeartbeat())
	if len(a.types()) != 1 || len(b.types()) != 0 || len(ungreeted.types()) != 0 {
		t.Fatalf("a=%v b=%v u=%v", a.types(), b.types(), ungreeted.types())
	}
}

// TargetRunnerSocketTest.aDeletedTargetsRunnerIsRetired: every connection is told it is DELETED
// and closed 1008 RUNNER_DELETED; the target's in-memory state is cleared.
func TestRegistryDeletedRetiresEveryConnection(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	a := portGreeted(r, "t1", "c", "a", "v")
	b := newPortSender("b")
	r.Register("t1", "c", b)
	other := portGreeted(r, "t2", "c2", "o", "v")
	r.Unregister(ctx, "a")
	r.Register("t1", "c", a)

	r.Deleted("t1", "target deleted")
	for _, s := range []*portSender{a, b} {
		f := s.last()
		if f["type"] != protocol.TypeRetire || f["kind"] != "DELETED" || f["reason"] != "target deleted" {
			t.Fatalf("%s got %v", s.id, f)
		}
		if closed, code, reason := s.closedWith(); !closed || code != 1008 || reason != "RUNNER_DELETED" {
			t.Fatalf("%s closed %v %d %q", s.id, closed, code, reason)
		}
	}
	if closed, _, _ := other.closedWith(); closed {
		t.Fatal("another target's runner was closed")
	}
	// The drop recorded before deletion is forgotten.
	if got := r.AbsentSince(ctx, "t1"); got == nil || !got.Equal(r.StartedAt()) {
		t.Fatalf("absentSince after delete = %v", got)
	}
}

// TargetRunnerSocketTest.aReregistrationClosesTheReplacedRunner...: only the connections of the
// replaced client are closed, 1008 RUNNER_REPLACED.
func TestRegistryReplacedClientClosesOnlyTheOldClient(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	old := portGreeted(r, "t1", "old-client", "a", "v")
	fresh := portGreeted(r, "t1", "new-client", "b", "v")
	r.ReplacedClient("t1", "")
	if closed, _, _ := old.closedWith(); closed {
		t.Fatal("an empty old client closed something")
	}
	r.ReplacedClient("t1", "old-client")
	if closed, code, reason := old.closedWith(); !closed || code != 1008 || reason != "RUNNER_REPLACED" {
		t.Fatalf("old closed %v %d %q", closed, code, reason)
	}
	if closed, _, _ := fresh.closedWith(); closed {
		t.Fatal("the new client's runner was closed")
	}
	// It is retired SUPERSEDED (no kind on the wire), never DELETED: a superseded runner exits
	// without sweeping, leaving the namespace and state volume to the runner that replaced it,
	// and does not redial into a RUNNER_DELETED close that would make it decommission itself.
	if f := old.last(); f["type"] != protocol.TypeRetire || f["kind"] != nil {
		t.Fatalf("replaced runner got %v, want a kindless retire", f)
	}
	if len(fresh.types()) != 0 {
		t.Fatalf("the new client's runner got %v", fresh.types())
	}
}

func TestRegistryHeartbeatTick(t *testing.T) {
	r := NewRegistry(time.Minute, 30*time.Second, 10*time.Second, nil, nil)
	now := time.Now().UTC()

	fresh := portGreeted(r, "t1", "c", "fresh", "new")
	stale := portGreeted(r, "t2", "c", "stale", "v")
	r.byConnID["stale"].LastHeardAt = now.Add(-time.Minute)

	// A draining runner past its grace with a serving successor is retired SUPERSEDED.
	superseded := newPortSender("superseded")
	r.Register("t1", "c", superseded)
	r.MarkGreeted(context.Background(), "superseded", "old", nil, "new")
	r.byConnID["superseded"].DrainingAt = now.Add(-time.Minute)

	// One past its grace with no successor is kept and pinged.
	alone := newPortSender("alone")
	r.Register("t3", "c", alone)
	r.MarkGreeted(context.Background(), "alone", "old", nil, "new")
	r.byConnID["alone"].DrainingAt = now.Add(-time.Minute)

	r.HeartbeatTick(now)

	if got := fresh.types(); !reflect.DeepEqual(got, []string{protocol.TypeHeartbeat}) {
		t.Fatalf("fresh got %v", got)
	}
	if closed, code, reason := stale.closedWith(); !closed || code != 1001 || reason != "heartbeat stale" || len(stale.types()) != 0 {
		t.Fatalf("stale closed %v %d %q, got %v", closed, code, reason, stale.types())
	}
	f := superseded.last()
	if f["type"] != protocol.TypeRetire || f["kind"] != nil {
		t.Fatalf("superseded got %v", f)
	}
	if closed, code, reason := superseded.closedWith(); !closed || code != 1000 || reason != "superseded" {
		t.Fatalf("superseded closed %v %d %q", closed, code, reason)
	}
	if got := alone.types(); !reflect.DeepEqual(got, []string{protocol.TypeHeartbeat}) {
		t.Fatalf("alone got %v", got)
	}
	if closed, _, _ := alone.closedWith(); closed {
		t.Fatal("a draining runner with no successor was closed")
	}
}

func TestRegistryAnnouncesNothingForAnUnseenDisconnect(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	l := &portListener{}
	r.SetConnectionListener(l.fn)
	r.Register("t1", "c", newPortSender("c1"))
	r.Unregister(ctx, "c1")
	if got := l.all(); len(got) != 0 {
		t.Fatalf("announced %+v for a target never announced connected", got)
	}
}

func TestRegistryLoginSeen(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	r.Register("t1", "c", newPortSender("u"))
	r.MarkLoginSeen("t1")
	if r.LoginSeen("t1") {
		t.Fatal("an ungreeted connection saw a login")
	}
	s := portGreeted(r, "t1", "c", "g", "v")
	if r.LoginSeen("t1") {
		t.Fatal("login seen before any loginState")
	}
	r.MarkLoginSeen("t1")
	if !r.LoginSeen("t1") {
		t.Fatal("login not seen after loginState")
	}
	_ = s.Close(1000, "")
	if r.LoginSeen("t1") {
		t.Fatal("a closed connection still counts its login")
	}
}

func TestRegistryResetInMemoryClosesEverything(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	a := portGreeted(r, "t1", "c", "a", "v")
	b := portGreeted(r, "t2", "c", "b", "v")
	r.ResetInMemory()
	for _, s := range []*portSender{a, b} {
		if closed, code, reason := s.closedWith(); !closed || code != 1000 || reason != "reset" {
			t.Fatalf("%s closed %v %d %q", s.id, closed, code, reason)
		}
	}
	if ids := r.ConnectedTargetIDs(); len(ids) != 0 {
		t.Fatalf("connected after reset = %v", ids)
	}
}

func TestConnectedTargetIDsListsEveryServingTarget(t *testing.T) {
	r := NewRegistry(time.Minute, 0, 0, nil, nil)
	portGreeted(r, "t1", "c", "a", "v")
	portGreeted(r, "t2", "c", "b", "v")
	r.Register("t3", "c", newPortSender("c"))
	ids := r.ConnectedTargetIDs()
	sort.Strings(ids)
	if !reflect.DeepEqual(ids, []string{"t1", "t2"}) {
		t.Fatalf("connected = %v", ids)
	}
}

func TestMarshalCapabilities(t *testing.T) {
	if MarshalCapabilities(nil) != nil {
		t.Fatal("nil capabilities marshalled")
	}
	if got := string(MarshalCapabilities(map[string]any{"b": 1, "a": true})); got != `{"a":true,"b":1}` {
		t.Fatalf("capabilities = %s", got)
	}
	if MarshalCapabilities(map[string]any{"bad": func() {}}) != nil {
		t.Fatal("an unencodable capability map marshalled")
	}
}
