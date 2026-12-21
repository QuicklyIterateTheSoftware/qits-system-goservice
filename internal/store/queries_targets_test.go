package store_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestQueriesTargetsCreateAndGet(t *testing.T) {
	q, ctx := openQ(t)
	cause := newID()
	id := newID()
	created, err := q.CreateTarget(ctx, store.CreateTargetParams{
		ID: id, Name: "node-b", Description: ptr("the b node"), SlotsTotal: 8,
		ReservedWorkspace: 1, ReservedDesk: 2, MaxWorkspace: ptr(int32(5)), MaxDesk: ptr(int32(3)),
		SlotsReported: ptr(int32(9)), SlotsSetting: ptr(int32(7)), SlotsByMemory: ptr(int32(6)),
		RegistrationTokenID: ptr("tok"), RegistrationTokenSubject: ptr("sub"),
		QuarantinedAt: ptr(at(1)), QuarantineReason: ptr("new"), CreatedAt: at(2), CausationID: &cause,
	})
	must(t, err)
	eq(t, "name", created.Name, "node-b")
	ptrEq(t, "description", created.Description, "the b node")
	eq(t, "reserved desk", created.ReservedDesk, int32(2))
	ptrEq(t, "max ws", created.MaxWorkspace, 5)
	ptrEq(t, "slots setting", created.SlotsSetting, 7)
	ptrEq(t, "token", created.RegistrationTokenID, "tok")
	timeEq(t, "quarantined", created.QuarantinedAt, at(1))
	ptrEq(t, "causation", created.CausationID, cause)
	eq(t, "host cleanup default", created.HostCleanup, "OWN")
	eq(t, "git mirror default", created.GitMirror, false)
	isNil(t, "client id", created.ClientID)

	plain, err := q.CreateTarget(ctx, store.CreateTargetParams{ID: newID(), Name: "node-a", CreatedAt: at(3)})
	must(t, err)
	isNil(t, "description nil", plain.Description)
	isNil(t, "max nil", plain.MaxDesk)

	if _, err := q.CreateTarget(ctx, store.CreateTargetParams{ID: newID(), Name: "node-a", CreatedAt: at(3)}); err == nil {
		t.Fatal("duplicate name accepted")
	}

	got, err := q.GetTarget(ctx, id)
	must(t, err)
	eq(t, "get", got.Name, "node-b")
	byName, err := q.GetTargetByName(ctx, "node-b")
	must(t, err)
	eq(t, "by name", byName.ID, id)
	locked, err := q.GetTargetForUpdate(ctx, id)
	must(t, err)
	eq(t, "for update", locked.ID, id)
	_, err = q.GetTarget(ctx, newID())
	mustNoRows(t, err)
	_, err = q.GetTargetByName(ctx, "none")
	mustNoRows(t, err)
	_, err = q.GetTargetForUpdate(ctx, newID())
	mustNoRows(t, err)
	_, err = q.GetTargetByClientID(ctx, ptr("none"))
	mustNoRows(t, err)

	list, err := q.ListTargets(ctx)
	must(t, err)
	sameSeq(t, "by name", ids(list, func(x store.Target) string { return x.Name }), []string{"node-a", "node-b"})

	must(t, q.DeleteTarget(ctx, id))
	_, err = q.GetTarget(ctx, id)
	mustNoRows(t, err)
}

func TestQueriesTargetsUpdates(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")
	id := tgt.ID

	t.Run("UpdateTarget", func(t *testing.T) {
		u, err := q.UpdateTarget(ctx, store.UpdateTargetParams{
			ID: id, Description: ptr("d"), SlotsTotal: 3, ReservedWorkspace: 1, ReservedDesk: 1,
			MaxWorkspace: ptr(int32(2)), MaxDesk: ptr(int32(2)), SlotsReported: ptr(int32(4)),
			SlotsSetting: ptr(int32(5)), SlotsByMemory: ptr(int32(6)), NodeMemoryReserveBytes: ptr(int64(1 << 30)),
			GitMirror: true, ArtifactsMirror: true, ImageMirror: true,
			NodeMirrorClientID: ptr("cid"), NodeMirrorClientSecret: ptr("sec"),
			NodeMirrorGitResetGeneration: 1, NodeMirrorGitResetAt: ptr(at(1)),
			NodeMirrorArtifactsResetGeneration: 2, NodeMirrorArtifactsResetAt: ptr(at(2)),
			NodeMirrorImagesResetGeneration: 3, NodeMirrorImagesResetAt: ptr(at(3)),
			MaxReleaseMemory: ptr(int32(2048)), HostCleanup: "NODE",
		})
		must(t, err)
		ptrEq(t, "description", u.Description, "d")
		eq(t, "slots total", u.SlotsTotal, int32(3))
		ptrEq(t, "reserve", u.NodeMemoryReserveBytes, int64(1<<30))
		eq(t, "mirrors", u.GitMirror && u.ArtifactsMirror && u.ImageMirror, true)
		ptrEq(t, "mirror client", u.NodeMirrorClientID, "cid")
		eq(t, "artifacts gen", u.NodeMirrorArtifactsResetGeneration, int64(2))
		timeEq(t, "images reset at", u.NodeMirrorImagesResetAt, at(3))
		ptrEq(t, "max release", u.MaxReleaseMemory, 2048)
		eq(t, "cleanup", u.HostCleanup, "NODE")
		_, err = q.UpdateTarget(ctx, store.UpdateTargetParams{ID: newID(), HostCleanup: "x"})
		mustNoRows(t, err)
	})

	t.Run("hello", func(t *testing.T) {
		u, err := q.UpdateTargetHello(ctx, store.UpdateTargetHelloParams{
			ID: id, SlotsReported: ptr(int32(10)), SlotsTotal: 9, SlotsByMemory: ptr(int32(8)),
			RunnerVersion: ptr("1.2.3"), Capabilities: []byte(`{"gpu":true}`), CredentialVolume: ptr("cred-1"), LastSeenAt: ptr(at(5)),
		})
		must(t, err)
		ptrEq(t, "version", u.RunnerVersion, "1.2.3")
		jsonEq(t, u.Capabilities, `{"gpu":true}`)
		ptrEq(t, "volume", u.CredentialVolume, "cred-1")
		// A hello without a credential volume keeps the one known.
		u, err = q.UpdateTargetHello(ctx, store.UpdateTargetHelloParams{ID: id, SlotsTotal: 9, LastSeenAt: ptr(at(6))})
		must(t, err)
		ptrEq(t, "volume kept", u.CredentialVolume, "cred-1")
		isNil(t, "slots reported cleared", u.SlotsReported)
		timeEq(t, "seen", u.LastSeenAt, at(6))

		must(t, q.UpdateTargetSeen(ctx, store.UpdateTargetSeenParams{ID: id, LastSeenAt: ptr(at(7))}))
		must(t, q.UpdateTargetDroppedAt(ctx, store.UpdateTargetDroppedAtParams{ID: id, DroppedAt: ptr(at(8))}))
		got, err := q.GetTarget(ctx, id)
		must(t, err)
		timeEq(t, "seen", got.LastSeenAt, at(7))
		timeEq(t, "dropped", got.DroppedAt, at(8))
		must(t, q.UpdateTargetDroppedAt(ctx, store.UpdateTargetDroppedAtParams{ID: id}))
		got, err = q.GetTarget(ctx, id)
		must(t, err)
		isNil(t, "dropped cleared", got.DroppedAt)
	})

	t.Run("login", func(t *testing.T) {
		u, err := q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{
			ID: id, LoginClaude: ptr("PRESENT"), LoginKimi: ptr("ABSENT"), LoginCheckedAt: ptr(at(1)), CredentialVolume: ptr("cred-2"),
		})
		must(t, err)
		ptrEq(t, "claude", u.LoginClaude, "PRESENT")
		ptrEq(t, "kimi", u.LoginKimi, "ABSENT")
		ptrEq(t, "volume replaced", u.CredentialVolume, "cred-2")
		u, err = q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{ID: id, LoginClaude: ptr("UNKNOWN")})
		must(t, err)
		ptrEq(t, "volume kept", u.CredentialVolume, "cred-2")
		isNil(t, "kimi cleared", u.LoginKimi)
		if _, err := q.UpdateTargetLogin(ctx, store.UpdateTargetLoginParams{ID: id, LoginClaude: ptr("BOGUS")}); err == nil {
			t.Fatal("check constraint not enforced")
		}
	})

	t.Run("health", func(t *testing.T) {
		u, err := q.UpdateTargetHealth(ctx, store.UpdateTargetHealthParams{
			ID: id, LastHealthCheckOk: ptr(true), LastHealthCheckAt: ptr(at(1)), Health: []byte(`{"disk":"ok"}`),
		})
		must(t, err)
		ptrEq(t, "ok", u.LastHealthCheckOk, true)
		jsonEq(t, u.Health, `{"disk":"ok"}`)
		u, err = q.UpdateTargetHealth(ctx, store.UpdateTargetHealthParams{ID: id})
		must(t, err)
		isNil(t, "ok cleared", u.LastHealthCheckOk)
		if u.Health != nil {
			t.Fatalf("health = %s, want nil", u.Health)
		}
	})

	t.Run("quarantine and greenlight", func(t *testing.T) {
		lid := newID()
		u, err := q.UpdateTargetQuarantine(ctx, store.UpdateTargetQuarantineParams{
			ID: id, QuarantinedAt: ptr(at(1)), QuarantineReason: ptr("unstarted"), UnstartedLeaseID: &lid,
			UnstartedLeaseGrantedAt: ptr(at(2)), UnstartedLeaseAt: ptr(at(3)),
		})
		must(t, err)
		ptrEq(t, "reason", u.QuarantineReason, "unstarted")
		ptrEq(t, "lease", u.UnstartedLeaseID, lid)
		timeEq(t, "granted", u.UnstartedLeaseGrantedAt, at(2))
		timeEq(t, "lease at", u.UnstartedLeaseAt, at(3))
		g, err := q.UpdateTargetGreenlight(ctx, id)
		must(t, err)
		isNil(t, "quarantined", g.QuarantinedAt)
		isNil(t, "reason", g.QuarantineReason)
		isNil(t, "lease", g.UnstartedLeaseID)
		isNil(t, "lease at", g.UnstartedLeaseAt)
		_, err = q.UpdateTargetGreenlight(ctx, newID())
		mustNoRows(t, err)
	})

	t.Run("memory and cpu", func(t *testing.T) {
		u, err := q.UpdateTargetMemory(ctx, store.UpdateTargetMemoryParams{
			ID: id, NodeOomKills: ptr(int64(1)), KernelOomKills: ptr(int64(2)), MemoryMaxBytes: ptr(int64(3)),
			MemoryTotalBytes: ptr(int64(4)), BuilderMemoryBytes: ptr(int64(5)), BuilderConcurrentBuilds: ptr(int32(6)),
			MemoryAvailableBytes: ptr(int64(7)), SwapTotalBytes: ptr(int64(8)), SwapFreeBytes: ptr(int64(9)),
			MemoryPressureFullAvg300: ptr(0.25), MemoryReportedAt: ptr(at(1)), SlotsTotal: 11, SlotsByMemory: ptr(int32(12)),
		})
		must(t, err)
		ptrEq(t, "node oom", u.NodeOomKills, 1)
		ptrEq(t, "kernel oom", u.KernelOomKills, 2)
		ptrEq(t, "builds", u.BuilderConcurrentBuilds, 6)
		ptrEq(t, "swap free", u.SwapFreeBytes, 9)
		ptrEq(t, "pressure", u.MemoryPressureFullAvg300, 0.25)
		eq(t, "slots", u.SlotsTotal, int32(11))
		ptrEq(t, "by memory", u.SlotsByMemory, 12)

		must(t, q.UpdateTargetCpu(ctx, store.UpdateTargetCpuParams{ID: id, CpuCount: ptr(int32(16)), CpuLoad: ptr(3.5)}))
		got, err := q.GetTarget(ctx, id)
		must(t, err)
		ptrEq(t, "cpus", got.CpuCount, 16)
		ptrEq(t, "load", got.CpuLoad, 3.5)
	})

	t.Run("slots total", func(t *testing.T) {
		u, err := q.UpdateTargetSlotsTotal(ctx, store.UpdateTargetSlotsTotalParams{ID: id, SlotsTotal: 2, SlotsByMemory: nil})
		must(t, err)
		eq(t, "slots", u.SlotsTotal, int32(2))
		isNil(t, "by memory", u.SlotsByMemory)
	})

	t.Run("onboarding token", func(t *testing.T) {
		onb := newID()
		must(t, q.UpdateTargetOnboardingToken(ctx, store.UpdateTargetOnboardingTokenParams{ID: id, OnboardingTokenID: ptr(onb)}))
		got, err := q.GetTarget(ctx, id)
		must(t, err)
		ptrEq(t, "onboarding", got.OnboardingTokenID, onb)
	})
}

func TestQueriesTargetRegistration(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")

	tok, err := q.UpdateTargetRegistrationToken(ctx, store.UpdateTargetRegistrationTokenParams{
		ID: tgt.ID, RegistrationTokenID: ptr("t1"), RegistrationTokenSubject: ptr("svc"),
	})
	must(t, err)
	ptrEq(t, "token", tok.RegistrationTokenID, "t1")
	ptrEq(t, "subject", tok.RegistrationTokenSubject, "svc")

	reg, err := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
		ID: tgt.ID, ClientID: ptr("client-1"), Capabilities: []byte(`["a"]`), RegisteredAt: ptr(at(1)),
		QuarantinedAt: ptr(at(2)), QuarantineReason: ptr("first registration"),
	})
	must(t, err)
	ptrEq(t, "client", reg.ClientID, "client-1")
	isNil(t, "token cleared", reg.RegistrationTokenID)
	isNil(t, "subject cleared", reg.RegistrationTokenSubject)
	jsonEq(t, reg.Capabilities, `["a"]`)
	timeEq(t, "registered", reg.RegisteredAt, at(1))
	timeEq(t, "quarantined", reg.QuarantinedAt, at(2))
	ptrEq(t, "reason", reg.QuarantineReason, "first registration")

	byClient, err := q.GetTargetByClientID(ctx, ptr("client-1"))
	must(t, err)
	eq(t, "by client", byClient.ID, tgt.ID)

	// Registering again keeps the earlier quarantine and capabilities when none are sent.
	reg, err = q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
		ID: tgt.ID, ClientID: ptr("client-2"), RegisteredAt: ptr(at(9)),
		QuarantinedAt: ptr(at(8)), QuarantineReason: ptr("second"),
	})
	must(t, err)
	jsonEq(t, reg.Capabilities, `["a"]`)
	timeEq(t, "quarantine kept", reg.QuarantinedAt, at(2))
	ptrEq(t, "reason kept", reg.QuarantineReason, "first registration")
	ptrEq(t, "client replaced", reg.ClientID, "client-2")

	// A second target cannot claim the same client id.
	other := mkTarget(t, ctx, q, "n2")
	if _, err := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{ID: other.ID, ClientID: ptr("client-2")}); err == nil {
		t.Fatal("duplicate client id accepted")
	}
}
