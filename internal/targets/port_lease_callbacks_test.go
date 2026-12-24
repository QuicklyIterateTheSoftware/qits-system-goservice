package targets_test

import (
	"slices"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// The runner callbacks, ported from the retired Java TargetConnectionEventsTest,
// TargetOomKillsTest, TargetLeaseResolversTest, NodeMirrorAckTest, ProbeImagesTest and
// TargetCommissionReconcileTest.

func leaseConnectionEvents(o *leaseOutbox, targetID string) []map[string]any {
	var out []map[string]any
	for _, e := range o.named("TargetConnectionChanged") {
		if e.payload["targetId"] == targetID {
			out = append(out, e.payload)
		}
	}
	return out
}

// aHelloAtThePinIsAnnouncedAsConnectedOnce / closingTheSocketIsAnnouncedAsDisconnectedOnce /
// aDrainingRunnerReadsUpgradingFromItsVersionToThePin / theSuccessorAtThePinEndsTheUpgrade /
// aHandoverAnnouncesNothing.
func TestLeaseConnectionChangesAreAnnouncedOnce(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.Connected || v.ConnectionState.String() != "DISCONNECTED" || v.ConnectedSince != nil {
		t.Fatalf("a target never connected reads %+v", v)
	}

	stale := r.connectWith(lab, protocol.Hello{RunnerVersion: "2020.101.1", Slots: 4})
	evs := leaseConnectionEvents(r.outbox, lab)
	if len(evs) != 1 || evs[0]["connected"] != false || evs[0]["connectionState"] != "UPGRADING" ||
		evs[0]["upgradingTo"] != leasePin || evs[0]["runnerVersion"] != "2020.101.1" || evs[0]["targetName"] != "lab" {
		t.Fatalf("upgrading events = %+v", evs)
	}
	up := stale.last(protocol.TypeUpgrade)
	if up == nil || up["version"] != leasePin {
		t.Fatalf("upgrade frame = %v", up)
	}
	if ack := stale.last(protocol.TypeAck); ack == nil || ack["slots"] != 0 {
		t.Fatalf("a draining runner's Ack = %v, want 0 slots", ack)
	}
	if v, _ := r.svc.GetTargetView(r.ctx, lab); v.ConnectionState.String() != "UPGRADING" || v.UpgradingTo == nil || *v.UpgradingTo != leasePin {
		t.Fatalf("an upgrading target reads %+v", v)
	}

	// The successor at the pin ends the upgrade and retires the old connection.
	next := r.connect(lab)
	evs = leaseConnectionEvents(r.outbox, lab)
	if len(evs) != 2 || evs[1]["connected"] != true || evs[1]["connectionState"] != "CONNECTED" {
		t.Fatalf("after the successor = %+v", evs)
	}
	if stale.IsOpen() {
		t.Fatal("the superseded connection stays open")
	}
	if ret := stale.last(protocol.TypeRetire); ret == nil {
		t.Fatal("the superseded runner was not retired")
	}
	if ack := next.last(protocol.TypeAck); ack == nil || ack["slots"] != 4 {
		t.Fatalf("the successor's Ack = %v", ack)
	}

	// A handover at the pin announces nothing.
	third := r.connect(lab)
	if evs := leaseConnectionEvents(r.outbox, lab); len(evs) != 2 {
		t.Fatalf("a handover announced %d events", len(evs)-2)
	}
	r.drop(lab)
	evs = leaseConnectionEvents(r.outbox, lab)
	if len(evs) != 3 || evs[2]["connected"] != false || evs[2]["connectionState"] != "DISCONNECTED" {
		t.Fatalf("after the close = %+v", evs)
	}
	_ = third
}

// A hello records what the runner says, adopts only the live leases it holds, and a target
// awaiting its first health check gets one at once (TargetHealthStartsTest).
func TestLeaseAHelloRecordsTheRunnerAndAdoptsItsLiveLeases(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.exec("update target set quarantined_at=now(), quarantine_reason=$2 where id=$1", lab, targets.AwaitingFirstHealthCheck)
	live := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "RUNNING")
	ended := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "ENDED")
	s := r.connectWith(lab, protocol.Hello{
		RunnerVersion: leasePin, Slots: 6, CredentialVolume: "qits-system-runner-credentials-lab",
		Capabilities: map[string]any{"docker": true, "kvm": true}, HeldLeases: []string{live, ended, "unknown"},
	})
	row := r.targetRow(lab)
	if *row.SlotsReported != 6 || *row.RunnerVersion != leasePin || *row.CredentialVolume != "qits-system-runner-credentials-lab" || row.LastSeenAt == nil {
		t.Fatalf("recorded = %+v", row)
	}
	ack := s.last(protocol.TypeAck)
	if adopted, _ := ack[protocol.AdoptedField].([]string); !slices.Equal(adopted, []string{live}) {
		t.Fatalf("adopted = %v", ack[protocol.AdoptedField])
	}
	if ack["slots"] != 0 {
		t.Fatalf("a quarantined target's Ack = %v slots", ack["slots"])
	}
	if s.last(protocol.TypeHealthCheck) == nil || s.last(protocol.TypeEstate) == nil {
		t.Fatal("a target awaiting its first check was not checked, or got no estate")
	}
	// A hello for a target that does not exist changes nothing.
	r.svc.OnHello(r.ctx, "00000000-0000-4000-8000-000000000999", "conn-x", protocol.Hello{RunnerVersion: leasePin})
}

// NodeMirrorAckTest: the Ack names the node mirrors a target runs with their client.
func TestLeaseTheAckNamesTheNodeMirrors(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	r.exec(`update target set image_mirror=true, node_mirror_client_id='mirror-lab', node_mirror_client_secret='s',
		node_mirror_git_reset_generation=1 where id=$1`, lab)
	s := r.connect(lab)
	ack := s.last(protocol.TypeAck)
	nm := ack["nodeMirror"].(map[string]any)
	if nm["git"] != true || nm["artifacts"] != true || nm["images"] != true || nm["clientId"] != "mirror-lab" ||
		nm["registryUrl"] != "https://registry.qits.wohlben.eu" {
		t.Fatalf("nodeMirror = %v", nm)
	}
	if ack["builderMemory"] != 8000 || ack["nodeMirrorResets"] == nil {
		t.Fatalf("ack = %v", ack)
	}
	images := ack["slotImages"].(map[string]any)
	if len(images) != 2 || images["release"] == "" || images["workspace"] == "" {
		t.Fatalf("slot images = %v", images)
	}
	plain := r.target("plain", 0)
	ps := r.connect(plain)
	if nm := ps.last(protocol.TypeAck)["nodeMirror"].(map[string]any); nm["git"] != false || len(nm) != 1 {
		t.Fatalf("a target without mirrors = %v", nm)
	}
	// SendAck of a target without a greeted runner, or unknown, sends nothing.
	r.svc.SendAck(r.ctx, r.target("offline", 0))
	r.svc.SendAck(r.ctx, "00000000-0000-4000-8000-000000000999")
}

// ProbeImagesTest (qits-4307): a moved login-probe image re-sends the Ack to every acked runner.
func TestLeaseAMovedProbeImageReSendsTheAck(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	first := s.last(protocol.TypeAck)["probeImage"]
	if first != nil {
		t.Fatalf("the first probe image = %v, want none before a workspace image is known", first)
	}
	if n := r.svc.RefreshProbeImages(r.ctx); n != 0 {
		t.Fatalf("an unmoved probe image re-sent %d Acks", n)
	}
	r.exec(`insert into warm_image (slot_type, package_name, version, image, updated_at)
		values ('WORKSPACE', 'qits/workspace', '2026.1220.1', 'registry.qits.wohlben.eu/qits/workspace:2026.1220.1', now())`)
	s.clear()
	r.svc.EstateTick(r.ctx)
	if ack := s.last(protocol.TypeAck); ack == nil || ack["probeImage"] != "registry.qits.wohlben.eu/qits/workspace:2026.1220.1" {
		t.Fatalf("the re-sent Ack = %v", ack)
	}
	if s.last(protocol.TypeEstate) == nil {
		t.Fatal("the estate tick pushed no estate")
	}
	if n := r.svc.RefreshProbeImages(r.ctx); n != 0 {
		t.Fatalf("a probe image already sent was re-sent %d times", n)
	}
	if evs := r.outbox.named("TargetLeaseChanged"); len(evs) != 0 {
		t.Fatalf("the tick published leases: %v", evs)
	}
}

// aNodeCounterThatRoseIsAnnouncedWithTheProjectsOccupyingTheTarget / aNodeKillCreditedToALeaseNamesItsLease /
// anInventoryWithoutTheFactsChangesNone (TargetOomKillsTest).
func TestLeaseANodeCounterThatRoseIsAnnouncedWithItsProjects(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.connect(lab)
	alpha, beta := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	withProject := func(state, project string) string {
		id := r.lease("WORKSPACE", "qits-workspaces", "ws-"+state+project, nil, &lab, state)
		r.exec("update lease set project_id=$2 where id=$1", id, project)
		return id
	}
	run := withProject("RUNNING", alpha)
	withProject("GRANTED", alpha)
	withProject("RUNNING", beta)
	// An EXITED lease no longer occupies the target: its project is not named (regression).
	withProject("EXITED", "33333333-3333-4333-8333-333333333333")
	max := int64(16 << 30)

	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{KernelOomKills: leasePtr(int64(10)), MemoryMaxBytes: &max}})
	if row := r.targetRow(lab); row.MemoryReportedAt == nil || *row.KernelOomKills != 10 || row.BuilderMemoryBytes != nil {
		t.Fatalf("the baseline = %+v", row)
	}
	if n := len(r.outbox.named("TargetOomKilled")); n != 0 {
		t.Fatalf("a first report announced %d kills", n)
	}
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{KernelOomKills: leasePtr(int64(13)), MemoryMaxBytes: &max}})
	evs := r.outbox.named("TargetOomKilled")
	if len(evs) != 1 {
		t.Fatalf("TargetOomKilled = %d, want 1", len(evs))
	}
	p := evs[0].payload
	projects := []string{}
	for _, v := range p["projectIds"].([]any) {
		projects = append(projects, v.(string))
	}
	slices.Sort(projects)
	if p["delta"] != float64(3) || p["targetName"] != "lab" || p["nodeOomKills"] != nil || !slices.Equal(projects, []string{alpha, beta}) ||
		len(p["leaseIds"].([]any)) != 0 {
		t.Fatalf("the kill = %v", p)
	}
	// A reboot (the counter went down) is a new baseline; a node counter replaces the kernel's.
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{KernelOomKills: leasePtr(int64(2)), MemoryMaxBytes: &max}})
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{NodeOomKills: leasePtr(int64(5)), KernelOomKills: leasePtr(int64(2)), MemoryMaxBytes: &max}})
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{NodeOomKills: leasePtr(int64(5)), KernelOomKills: leasePtr(int64(9)), MemoryMaxBytes: &max}})
	if n := len(r.outbox.named("TargetOomKilled")); n != 1 {
		t.Fatalf("baselines announced kills: %d", n)
	}
	// A kill credited to a lease in the same inventory names it.
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{
		Leases: []protocol.LeaseReport{{LeaseID: run, State: "RUNNING", OomKills: leasePtr(int64(1))}},
		Node:   &protocol.NodeFacts{NodeOomKills: leasePtr(int64(6)), KernelOomKills: leasePtr(int64(9)), MemoryMaxBytes: &max, BuilderConcurrentBuilds: leasePtr(1)},
	})
	evs = r.outbox.named("TargetOomKilled")
	if len(evs) != 2 || evs[1].payload["nodeOomKills"] != float64(6) || evs[1].payload["leaseIds"].([]any)[0] != run {
		t.Fatalf("the credited kill = %+v", evs)
	}
	if row := r.targetRow(lab); *row.BuilderConcurrentBuilds != 1 {
		t.Fatalf("builder width = %v", row.BuilderConcurrentBuilds)
	}
	// An inventory without the facts changes none.
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{})
	if row := r.targetRow(lab); *row.NodeOomKills != 6 || *row.MemoryMaxBytes != max {
		t.Fatalf("an inventory without facts changed them: %+v", row)
	}
}

// A node whose memory moved is resized and its runner told; a CPU that turns busy asks a pass
// (NodeCpuFrameTest, SlotsByMemoryTest).
func TestLeaseANodeThatMovedIsResizedAndItsCpuRecorded(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	s := r.connect(lab)
	// A charge for workspaces, so the memory sizes the slots.
	charged := r.lease("WORKSPACE", "qits-workspaces", "ws-charge", nil, &lab, "ENDED")
	r.exec("update lease set granted_at=now(), memory_peak_bytes=$2, spec='{\"image\":\"x\",\"limits\":{\"memory\":\"2g\"}}' where id=$1", charged, int64(2<<30))
	s.clear()
	total := int64(8 << 30)
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{
		MemoryTotalBytes: &total, CPUCount: leasePtr(4), CPULoad1: leasePtr(0.5),
	}})
	row := r.targetRow(lab)
	if row.MemoryTotalBytes == nil || *row.MemoryTotalBytes != total || row.CpuCount == nil || *row.CpuCount != 4 || row.CpuLoad == nil {
		t.Fatalf("recorded = %+v", row)
	}
	if row.SlotsByMemory != nil && s.last(protocol.TypeAck) == nil {
		t.Fatal("a target resized by its memory told its runner nothing")
	}
	// Busy now: recorded.
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Node: &protocol.NodeFacts{
		MemoryTotalBytes: &total, CPUCount: leasePtr(4), CPULoad1: leasePtr(6.0),
	}})
	if row := r.targetRow(lab); *row.CpuLoad != 6.0 {
		t.Fatalf("load = %v", *row.CpuLoad)
	}
	// Facts for a target that does not exist are dropped.
	r.svc.OnInventory(r.ctx, "00000000-0000-4000-8000-000000000999", protocol.Inventory{Node: &protocol.NodeFacts{CPUCount: leasePtr(1)}})
}

// everyReportsResolversLandOnTheRunningLeaseAndPublishNothing (TargetLeaseResolversTest) and the
// inventory's lease reports: a start, an exit with its digest, the volumes a runner no longer holds.
func TestLeaseAnInventoryAppliesItsLeaseReports(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 8000)
	r.connect(lab)
	granted := r.lease("WORKSPACE", "qits-workspaces", "ws-1", nil, &lab, "GRANTED")
	running := r.lease("WORKSPACE", "qits-workspaces", "ws-2", nil, &lab, "RUNNING")
	build := r.lease("IMAGE_BUILD", "qits-ci", "img-1", leasePtr("rel-rr-1"), &lab, "RUNNING")

	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{Leases: []protocol.LeaseReport{
		{LeaseID: granted, State: "RUNNING"},
		{LeaseID: running, State: "RUNNING", Resolvers: []string{"1.1.1.1"}, HasResolvers: true, ResolversStale: leasePtr(true)},
		{LeaseID: build, State: "EXITED", ExitCode: leasePtr(0), Digest: leasePtr("sha256:feed")},
	}})
	if l := r.leaseRow(granted); l.State != "RUNNING" || l.StartedAt == nil {
		t.Fatalf("granted = %s", l.State)
	}
	if l := r.leaseRow(running); string(l.Resolvers) != `["1.1.1.1"]` || !l.ResolversStale {
		t.Fatalf("resolvers = %s %v", l.Resolvers, l.ResolversStale)
	}
	if l := r.leaseRow(build); l.State != "EXITED" || l.Digest == nil || *l.Digest != "sha256:feed" {
		t.Fatalf("build = %s %v", l.State, l.Digest)
	}
	for _, e := range r.outbox.named("TargetLeaseChanged") {
		if e.payload["leaseId"] == running {
			t.Fatal("resolvers alone published a TargetLeaseChanged")
		}
	}
	if row := r.targetRow(lab); row.LastSeenAt == nil {
		t.Fatal("an inventory did not mark the target seen")
	}

	// A purged volume the runner no longer holds is deleted.
	if _, _, err := r.svc.HoldWorkVolume(r.ctx, leaseRelease, "rel-rr-9", &lab, false, nil); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if _, _, err := r.svc.PurgeWorkVolume(r.ctx, leaseRelease, "rel-rr-9", false); err != nil {
		t.Fatalf("purge: %v", err)
	}
	r.svc.OnInventory(r.ctx, lab, protocol.Inventory{})
	if _, err := r.q.GetWorkVolume(r.ctx, store.GetWorkVolumeParams{OwnerApp: leaseRelease, WorkKey: "rel-rr-9"}); err == nil {
		t.Fatal("the purged volume is still there")
	}
}

// OnLoginState records the harness logins and announces a change once.
func TestLeaseALoginStateIsRecordedAndAChangeAnnounced(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.connect(lab)
	at := "2026-12-20T10:00:00Z"
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "ABSENT", Kimi: "UNKNOWN", Agy: "ABSENT", CheckedAt: at, Volume: "creds-lab"})
	row := r.targetRow(lab)
	if *row.LoginClaude != "ABSENT" || *row.LoginAgy != "ABSENT" || *row.CredentialVolume != "creds-lab" || row.LoginCheckedAt.UTC().Format(time.RFC3339) != at {
		t.Fatalf("recorded = %v %v %v %v", *row.LoginClaude, row.LoginAgy, row.CredentialVolume, row.LoginCheckedAt)
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "ABSENT", Kimi: "UNKNOWN", Agy: "ABSENT", CheckedAt: "not a time"})
	if n := len(r.outbox.named("TargetLoginChanged")); n != 1 {
		t.Fatalf("TargetLoginChanged = %d, want 1", n)
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "PRESENT", Kimi: "PRESENT", Agy: "PRESENT"})
	if n := len(r.outbox.named("TargetLoginChanged")); n != 2 {
		t.Fatalf("TargetLoginChanged after the sign-in = %d, want 2", n)
	}
	if row := r.targetRow(lab); *row.CredentialVolume != "creds-lab" {
		t.Fatal("a report without a volume dropped the stored one")
	}
	r.svc.OnLoginState(r.ctx, "00000000-0000-4000-8000-000000000999", protocol.LoginState{Claude: "PRESENT"})
}

// qits-4834: a probe with no answer says nothing about the login. The last
// answer stands until the first unanswered probe is LoginUnansweredGrace old;
// a real ABSENT counts at once.
func TestLeaseAProbeWithNoAnswerKeepsTheLastAnsweredLoginForAWhile(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab := r.target("lab", 0)
	r.connect(lab)
	t0 := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339Nano) }
	grantable := func() int {
		c, err := r.svc.Capacity(r.ctx, apigen.SlotTypeWorkspace.String())
		if err != nil {
			t.Fatal(err)
		}
		return int(c.Grantable)
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "PRESENT", Kimi: "ABSENT", Agy: "PRESENT", CheckedAt: at(0)})
	announced := len(r.outbox.named("TargetLoginChanged"))
	signedIn := grantable()
	if signedIn == 0 {
		t.Fatal("a signed-in target grants no workspace")
	}

	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "UNKNOWN", Agy: "UNKNOWN", CheckedAt: at(time.Minute)})
	row := r.targetRow(lab)
	if *row.LoginClaude != "PRESENT" || *row.LoginKimi != "ABSENT" || *row.LoginAgy != "PRESENT" {
		t.Fatalf("held = %v %v %v, want the last answer", *row.LoginClaude, *row.LoginKimi, *row.LoginAgy)
	}
	if !row.LoginReadAt.Equal(t0) || !row.LoginUnansweredSince.Equal(t0.Add(time.Minute)) ||
		!row.LoginCheckedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("readAt %v unansweredSince %v checkedAt %v", row.LoginReadAt, row.LoginUnansweredSince, row.LoginCheckedAt)
	}
	if n := len(r.outbox.named("TargetLoginChanged")); n != announced {
		t.Fatal("an unanswered probe announced a change")
	}
	if g := grantable(); g != signedIn {
		t.Fatalf("one unanswered probe cost workspace slots: %d, was %d", g, signedIn)
	}

	// The next answer ends it.
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "PRESENT", Kimi: "ABSENT", CheckedAt: at(2 * time.Minute)})
	row = r.targetRow(lab)
	if !row.LoginReadAt.Equal(t0.Add(2*time.Minute)) || row.LoginUnansweredSince != nil {
		t.Fatalf("readAt %v unansweredSince %v", row.LoginReadAt, row.LoginUnansweredSince)
	}

	// Silence for the whole grace reads UNKNOWN, and says since when.
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "ABSENT", CheckedAt: at(3 * time.Minute)})
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "ABSENT", CheckedAt: at(10 * time.Minute)})
	if row = r.targetRow(lab); *row.LoginClaude != "PRESENT" {
		t.Fatal("inside the grace the login is no longer held")
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "ABSENT", CheckedAt: at(3*time.Minute + targets.LoginUnansweredGrace)})
	row = r.targetRow(lab)
	if *row.LoginClaude != "UNKNOWN" || !row.LoginUnansweredSince.Equal(t0.Add(3*time.Minute)) ||
		!row.LoginReadAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("after the grace = %v since %v readAt %v", *row.LoginClaude, row.LoginUnansweredSince, row.LoginReadAt)
	}
	if g := grantable(); g != 0 {
		t.Fatalf("a login unread for the whole grace still grants %d workspaces", g)
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "ABSENT", CheckedAt: at(30 * time.Minute)})
	if row = r.targetRow(lab); !row.LoginUnansweredSince.Equal(t0.Add(3 * time.Minute)) {
		t.Fatal("a later unanswered probe moved when the silence began")
	}

	// A real ABSENT counts at once, and an UNKNOWN after it holds ABSENT.
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "PRESENT", Kimi: "ABSENT", CheckedAt: at(31 * time.Minute)})
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "ABSENT", Kimi: "ABSENT", CheckedAt: at(32 * time.Minute)})
	if row = r.targetRow(lab); *row.LoginClaude != "ABSENT" || grantable() != 0 {
		t.Fatal("an answered ABSENT did not count at once")
	}
	r.svc.OnLoginState(r.ctx, lab, protocol.LoginState{Claude: "UNKNOWN", Kimi: "UNKNOWN", CheckedAt: at(33 * time.Minute)})
	if row = r.targetRow(lab); *row.LoginClaude != "ABSENT" {
		t.Fatal("an unanswered probe after ABSENT changed it")
	}
}

// TargetCommissionReconcileTest: clients and registration tokens no target names are reaped.
func TestLeaseOrphanedClientsAndTokensAreReaped(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	reg, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	row := r.targetRow(reg.Target.ID)
	done, err := r.svc.RegisterTarget(r.ctx, reg.Target.ID, *row.RegistrationTokenSubject, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	// Commission an orphan of each kind by declaring and deleting rows behind the service's back.
	other, err := r.svc.CreateTarget(r.ctx, targets.CreateTargetInput{Name: "gone"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	orow := r.targetRow(other.Target.ID)
	gone, err := r.svc.RegisterTarget(r.ctx, other.Target.ID, *orow.RegistrationTokenSubject, nil)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	r.exec("delete from target where id=$1", other.Target.ID)

	r.idp.Requests = nil
	r.svc.CommissionReconcileTick(r.ctx)
	if !slices.Contains(r.idp.Requests, "DELETE /idp/api/clients/"+gone.ClientID) {
		t.Fatalf("the orphaned client was not reaped: %v", r.idp.Requests)
	}
	if slices.Contains(r.idp.Requests, "DELETE /idp/api/clients/"+done.ClientID) {
		t.Fatal("a live target's client was reaped")
	}
}
