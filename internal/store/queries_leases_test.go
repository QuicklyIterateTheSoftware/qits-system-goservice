package store_test

import (
	"fmt"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestQueriesLeaseCreateGetUpdate(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")
	pin, avoid, proj, cause := newID(), newID(), newID(), newID()

	l, err := q.CreateLease(ctx, store.CreateLeaseParams{
		ID: newID(), SlotType: "RELEASE", OwnerApp: "qits-ci", OwnerRef: "r1", ProjectID: &proj,
		WorkKey: ptr("wk"), PinTargetID: &pin, AvoidTargetID: &avoid, TargetID: &tgt.ID, Priority: 7,
		State: "GRANTED", Spec: []byte(`{"image":"x"}`), SpecHash: ptr("h"), Adopt: []byte(`{"a":1}`),
		Detail: ptr("d"), RequestedAt: at(1), CausationID: &cause, ReleaseMemory: ptr(int32(256)),
		Repository: ptr("repo"),
	})
	must(t, err)
	eq(t, "slot", l.SlotType, "RELEASE")
	ptrEq(t, "project", l.ProjectID, proj)
	ptrEq(t, "pin", l.PinTargetID, pin)
	ptrEq(t, "avoid", l.AvoidTargetID, avoid)
	ptrEq(t, "target", l.TargetID, tgt.ID)
	eq(t, "priority", l.Priority, int32(7))
	jsonEq(t, l.Adopt, `{"a":1}`)
	if l.ImageBuild != nil {
		t.Fatalf("image build = %s, want nil", l.ImageBuild)
	}
	ib := mkLease(t, ctx, q, leaseOpts{slot: "IMAGE_BUILD", state: "QUEUED"})
	jsonEq(t, ib.ImageBuild, `{"repo":"x"}`)
	ptrEq(t, "image build release memory", ib.ReleaseMemory, 512)
	jsonEq(t, l.Resolvers, `[]`)
	ptrEq(t, "release memory", l.ReleaseMemory, 256)
	ptrEq(t, "repository", l.Repository, "repo")
	ptrEq(t, "causation", l.CausationID, cause)
	eq(t, "generation", l.Generation, int64(0))
	eq(t, "memory generation", l.MemoryGeneration, int64(0))
	isNil(t, "role", l.Role)
	isNil(t, "granted", l.GrantedAt)

	// One live lease per owner and ref.
	if _, err := q.CreateLease(ctx, store.CreateLeaseParams{
		ID: newID(), SlotType: "WORKSPACE", OwnerApp: "qits-ci", OwnerRef: "r1", State: "QUEUED", Spec: []byte(`{}`), RequestedAt: at(2),
	}); err == nil {
		t.Fatal("duplicate live owner/ref accepted")
	}

	got, err := q.GetLease(ctx, l.ID)
	must(t, err)
	eq(t, "get", got.ID, l.ID)
	_, err = q.GetLease(ctx, newID())
	mustNoRows(t, err)

	upd := update(t, ctx, q, l, func(p *store.UpdateLeaseParams) {
		p.TargetID, p.AvoidTargetID = nil, nil
		p.State = "FAILED"
		p.Spec = []byte(`{"image":"y"}`)
		p.SpecHash = ptr("h2")
		p.ExitCode = ptr(int32(2))
		p.Detail = ptr("boom")
		p.GrantedAt, p.StartedAt, p.EndedAt = ptr(at(3)), ptr(at(4)), ptr(at(5))
		p.EndingSince, p.EndingNudgedAt = ptr(at(6)), ptr(at(7))
		p.OomKills, p.OomEvents, p.MemoryPeakBytes = ptr(int64(1)), ptr(int64(2)), ptr(int64(3))
		p.OomKilled = ptr(true)
		p.Resolvers = []byte(`["r1"]`)
		p.ResolversStale = true
		p.Generation = 4
		p.ReleaseMemory = ptr(int32(300))
		p.ReleaseMemoryRequested = ptr(int32(400))
		p.ReleaseMemoryRequestedAt = ptr(at(8))
		p.MemoryLimitBytes = ptr(int64(1 << 20))
		p.Digest = ptr("sha256:abc")
		p.MemoryGeneration = 5
		p.MemoryLimitGeneration = ptr(int64(6))
	})
	isNil(t, "target cleared", upd.TargetID)
	isNil(t, "avoid cleared", upd.AvoidTargetID)
	eq(t, "state", upd.State, "FAILED")
	eq(t, "priority", upd.Priority, int32(7))
	jsonEq(t, upd.Spec, `{"image":"y"}`)
	ptrEq(t, "exit", upd.ExitCode, 2)
	ptrEq(t, "detail", upd.Detail, "boom")
	timeEq(t, "granted", upd.GrantedAt, at(3))
	timeEq(t, "started", upd.StartedAt, at(4))
	timeEq(t, "ended", upd.EndedAt, at(5))
	timeEq(t, "ending since", upd.EndingSince, at(6))
	timeEq(t, "nudged", upd.EndingNudgedAt, at(7))
	ptrEq(t, "oom kills", upd.OomKills, 1)
	ptrEq(t, "oom events", upd.OomEvents, 2)
	ptrEq(t, "peak", upd.MemoryPeakBytes, 3)
	ptrEq(t, "oom", upd.OomKilled, true)
	jsonEq(t, upd.Resolvers, `["r1"]`)
	eq(t, "stale", upd.ResolversStale, true)
	eq(t, "generation", upd.Generation, int64(4))
	ptrEq(t, "release memory", upd.ReleaseMemory, 300)
	ptrEq(t, "requested", upd.ReleaseMemoryRequested, 400)
	timeEq(t, "requested at", upd.ReleaseMemoryRequestedAt, at(8))
	ptrEq(t, "limit", upd.MemoryLimitBytes, 1<<20)
	ptrEq(t, "digest", upd.Digest, "sha256:abc")
	eq(t, "memory generation", upd.MemoryGeneration, int64(5))
	ptrEq(t, "limit generation", upd.MemoryLimitGeneration, 6)

	// The memory generation never moves backwards.
	back := update(t, ctx, q, upd, func(p *store.UpdateLeaseParams) { p.MemoryGeneration = 2 })
	eq(t, "greatest", back.MemoryGeneration, int64(5))

	_, err = q.UpdateLease(ctx, store.UpdateLeaseParams{ID: newID(), State: "QUEUED", Spec: []byte(`{}`), Resolvers: []byte(`[]`)})
	mustNoRows(t, err)
}

func TestQueriesLeaseTransaction(t *testing.T) {
	pool, q, ctx := openPool(t)
	l := mkLease(t, ctx, q, leaseOpts{})
	bump := func(l store.Lease) store.UpdateLeaseParams {
		p := updateParams(l)
		p.Generation = 42
		return p
	}

	tx, err := pool.Begin(ctx)
	must(t, err)
	qt := q.WithTx(tx)
	locked, err := qt.GetLeaseForUpdate(ctx, l.ID)
	must(t, err)
	eq(t, "locked", locked.ID, l.ID)
	_, err = qt.UpdateLease(ctx, bump(locked))
	must(t, err)
	outside, err := q.GetLease(ctx, l.ID)
	must(t, err)
	eq(t, "invisible before commit", outside.Generation, l.Generation)
	must(t, tx.Rollback(ctx))
	outside, err = q.GetLease(ctx, l.ID)
	must(t, err)
	eq(t, "rolled back", outside.Generation, l.Generation)

	tx, err = pool.Begin(ctx)
	must(t, err)
	_, err = q.WithTx(tx).UpdateLease(ctx, bump(l))
	must(t, err)
	must(t, tx.Commit(ctx))
	outside, err = q.GetLease(ctx, l.ID)
	must(t, err)
	eq(t, "committed", outside.Generation, 42)

	_, err = q.GetLeaseForUpdate(ctx, newID())
	mustNoRows(t, err)
}

// The writes of an allocation pass change a lease only while it is as the pass read it (qits-5159).
func TestQueriesLeaseWritesOfAPass(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")
	l := mkLease(t, ctx, q, leaseOpts{slot: "RELEASE", state: "QUEUED"})
	l = update(t, ctx, q, l, func(p *store.UpdateLeaseParams) {
		p.SpecHash = ptr("h")
		p.ReleaseMemoryRequested, p.ReleaseMemoryRequestedAt = ptr(int32(700)), ptr(at(1))
		p.MemoryGeneration = 5
	})

	type read struct {
		state             string
		hash              *string
		memory, requested *int32
	}
	grant := func(r read) (store.Lease, error) {
		return q.GrantQueuedLease(ctx, store.GrantQueuedLeaseParams{ID: l.ID, TargetID: tgt.ID, GrantedAt: at(2),
			ReadState: r.state, ReadSpecHash: r.hash, ReadReleaseMemory: r.memory, ReadReleaseMemoryRequested: r.requested})
	}
	grow := func(r read) (store.Lease, error) {
		return q.GrowLease(ctx, store.GrowLeaseParams{ID: l.ID, ReleaseMemory: 700, GenerationStep: 1,
			ReadState: r.state, ReadSpecHash: r.hash, ReadReleaseMemory: r.memory, ReadReleaseMemoryRequested: r.requested})
	}
	detail := func(r read) (store.Lease, error) {
		return q.SetLeaseDetail(ctx, store.SetLeaseDetailParams{ID: l.ID, Detail: ptr("waits"),
			ReadState: r.state, ReadSpecHash: r.hash, ReadReleaseMemory: r.memory, ReadReleaseMemoryRequested: r.requested})
	}

	h, mem, req := ptr("h"), ptr(int32(512)), ptr(int32(700))
	for _, stale := range []read{
		{"RUNNING", h, mem, req},
		{"QUEUED", ptr("old"), mem, req}, {"QUEUED", nil, mem, req},
		{"QUEUED", h, ptr(int32(1)), req}, {"QUEUED", h, nil, req},
		{"QUEUED", h, mem, ptr(int32(1))}, {"QUEUED", h, mem, nil},
	} {
		for _, write := range []func(read) (store.Lease, error){grant, grow, detail} {
			_, err := write(stale)
			mustNoRows(t, err)
		}
	}

	got, err := detail(read{"QUEUED", h, mem, req})
	must(t, err)
	ptrEq(t, "detail", got.Detail, "waits")
	eq(t, "state", got.State, "QUEUED")

	got, err = grant(read{"QUEUED", h, mem, req})
	must(t, err)
	eq(t, "granted", got.State, "GRANTED")
	ptrEq(t, "target", got.TargetID, tgt.ID)
	timeEq(t, "granted at", got.GrantedAt, at(2))
	isNil(t, "detail", got.Detail)
	ptrEq(t, "still requested", got.ReleaseMemoryRequested, 700)

	got, err = grow(read{"GRANTED", h, mem, req})
	must(t, err)
	ptrEq(t, "grown", got.ReleaseMemory, 700)
	eq(t, "memory generation", got.MemoryGeneration, int64(6))
	isNil(t, "requested", got.ReleaseMemoryRequested)
	isNil(t, "requested at", got.ReleaseMemoryRequestedAt)

	// Two nulls are the same.
	bare := mkLease(t, ctx, q, leaseOpts{state: "QUEUED"})
	_, err = q.SetLeaseDetail(ctx, store.SetLeaseDetailParams{ID: bare.ID, Detail: ptr("waits"), ReadState: "QUEUED"})
	must(t, err)
}

// leaseFixture is a small estate shared by the list queries.
type leaseFixture struct {
	tgt, other                       store.Target
	queued, queuedHigh               store.Lease
	granted, running, preparer       store.Lease
	ending, grantedKeyed, endedPrice store.Lease
	endedPlain                       store.Lease
}

func newLeaseFixture(t *testing.T) (*store.Queries, leaseFixture) {
	q, ctx := openQ(t)
	var f leaseFixture
	f.tgt = mkTarget(t, ctx, q, "n1")
	f.other = mkTarget(t, ctx, q, "n2")
	T := f.tgt.ID
	f.queued = mkLease(t, ctx, q, leaseOpts{minute: 1, spec: `{"image":"img:1"}`, prio: 5})
	f.granted = mkLease(t, ctx, q, leaseOpts{minute: 2, state: "GRANTED", target: T})
	f.running = mkLease(t, ctx, q, leaseOpts{minute: 3, state: "RUNNING", slot: "RELEASE", workKey: "rel-a", target: T, spec: `{"image":"rel:1"}`})
	f.preparer = mkLease(t, ctx, q, leaseOpts{minute: 4, state: "RUNNING", slot: "RELEASE", role: "PREPARER", workKey: "prep", target: T, spec: `{"image":"rel:2"}`})
	f.ending = mkLease(t, ctx, q, leaseOpts{minute: 5, state: "ENDING", target: T, spec: `{"image":"img:2"}`})
	f.grantedKeyed = mkLease(t, ctx, q, leaseOpts{minute: 6, state: "GRANTED", slot: "IMAGE_BUILD", workKey: "w", target: T, detail: ptr("reported")})
	f.endedPrice = mkLease(t, ctx, q, leaseOpts{minute: 7, state: "ENDED", reserved: true, target: T})
	f.endedPlain = mkLease(t, ctx, q, leaseOpts{minute: 8, state: "ENDED", reserved: true})
	f.queuedHigh = mkLease(t, ctx, q, leaseOpts{minute: 9, prio: 9, spec: `{"image":"img:3"}`})

	f.running = update(t, ctx, q, f.running, func(p *store.UpdateLeaseParams) {
		p.GrantedAt = ptr(at(10))
		p.ReleaseMemoryRequested = ptr(int32(600))
		p.ReleaseMemoryRequestedAt = ptr(at(11))
	})
	f.preparer = update(t, ctx, q, f.preparer, func(p *store.UpdateLeaseParams) { p.GrantedAt = ptr(at(12)) })
	f.granted = update(t, ctx, q, f.granted, func(p *store.UpdateLeaseParams) { p.GrantedAt = ptr(at(13)) })
	f.ending = update(t, ctx, q, f.ending, func(p *store.UpdateLeaseParams) { p.EndingSince = ptr(at(14)) })
	f.grantedKeyed = update(t, ctx, q, f.grantedKeyed, func(p *store.UpdateLeaseParams) { p.GrantedAt = ptr(at(15)) })
	f.endedPrice = update(t, ctx, q, f.endedPrice, func(p *store.UpdateLeaseParams) {
		p.GrantedAt, p.EndedAt = ptr(at(16)), ptr(at(17))
	})
	f.endedPlain = update(t, ctx, q, f.endedPlain, func(p *store.UpdateLeaseParams) { p.EndedAt = ptr(at(18)) })
	return q, f
}

func TestQueriesLeaseLists(t *testing.T) {
	q, f := newLeaseFixture(t)
	ctx := t.Context()
	T := f.tgt.ID

	list := func(name string, rows []store.Lease, err error, want ...store.Lease) {
		t.Helper()
		must(t, err)
		sameSeq(t, name, leaseIDs(rows), leaseIDs(want))
	}

	t.Run("filtered", func(t *testing.T) {
		rows, err := q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{})
		list("default hides ended", rows, err, f.queued, f.granted, f.running, f.preparer, f.ending, f.grantedKeyed, f.queuedHigh)
		rows, err = q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{State: ptr("ENDED")})
		list("ended", rows, err, f.endedPrice, f.endedPlain)
		rows, err = q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{State: ptr("GRANTED"), SlotType: ptr("IMAGE_BUILD")})
		list("state+slot", rows, err, f.grantedKeyed)
		rows, err = q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{TargetID: &T, SlotType: ptr("RELEASE")})
		list("target+slot", rows, err, f.running, f.preparer)
		rows, err = q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{OwnerApp: ptr("nobody")})
		list("owner", rows, err)
		rows, err = q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{TargetID: &f.other.ID})
		list("other target", rows, err)
	})

	t.Run("queue and growth", func(t *testing.T) {
		rows, err := q.ListQueuedLeases(ctx)
		list("queued by priority", rows, err, f.queuedHigh, f.queued)
		rows, err = q.ListGrowingLeases(ctx)
		list("growing", rows, err, f.running)
	})

	t.Run("occupying", func(t *testing.T) {
		rows, err := q.ListOccupyingLeases(ctx)
		list("occupying", rows, err, f.granted, f.running, f.preparer, f.ending, f.grantedKeyed)
		rows, err = q.ListOccupyingLeasesByTarget(ctx, &T)
		list("occupying on target", rows, err, f.granted, f.running, f.preparer, f.ending, f.grantedKeyed)
		rows, err = q.ListOccupyingLeasesByTargetForUpdate(ctx, &T)
		list("occupying on target, locked", rows, err, f.granted, f.running, f.preparer, f.ending, f.grantedKeyed)
		rows, err = q.ListOccupyingLeasesByTarget(ctx, &f.other.ID)
		list("occupying on other", rows, err)
		rows, err = q.ListEndingLeases(ctx)
		list("ending", rows, err, f.ending)
	})

	t.Run("granted reports", func(t *testing.T) {
		rows, err := q.ListGrantedWithoutWorkKey(ctx)
		list("without work key", rows, err, f.granted)
		rows, err = q.ListGrantedUnreported(ctx)
		list("unreported", rows, err, f.granted)
	})

	t.Run("deadlines and estate", func(t *testing.T) {
		rows, err := q.ListOnTargetsForAbsentDeadline(ctx)
		list("absent deadline", rows, err, f.running, f.ending, f.grantedKeyed)
		rows, err = q.ListTargetEstateLeases(ctx, &T)
		list("estate", rows, err, f.granted, f.running, f.preparer, f.ending, f.grantedKeyed)
		rows, err = q.ListLiveLeasesWithProjectOnTarget(ctx, &T)
		must(t, err)
		eq(t, "with project", len(rows), 5)
		rows, err = q.ListPreparerLeases(ctx)
		list("preparer", rows, err, f.preparer)
		rows, err = q.ListReleaseLeasesOnTargetNonPreparer(ctx, &T)
		list("release and image-build non-preparer", rows, err, f.running, f.grantedKeyed)
		rows, err = q.ListLiveLeasesByOwnerAndWorkKey(ctx, store.ListLiveLeasesByOwnerAndWorkKeyParams{OwnerApp: "qits-ci", WorkKey: ptr("rel-a")})
		list("owner+key", rows, err, f.running)
		rows, err = q.ListLiveLeasesByOwnerAndWorkKey(ctx, store.ListLiveLeasesByOwnerAndWorkKeyParams{OwnerApp: "qits-ci", WorkKey: ptr("none")})
		list("owner+missing key", rows, err)
	})

	t.Run("counts", func(t *testing.T) {
		n, err := q.CountLiveLeasesOnTarget(ctx, &T)
		must(t, err)
		eq(t, "live on target", n, int64(5))
		n, err = q.CountInUseWorkVolumeLeases(ctx, store.CountInUseWorkVolumeLeasesParams{OwnerApp: "qits-ci", WorkKey: ptr("rel-a")})
		must(t, err)
		eq(t, "in use", n, int64(1))
		n, err = q.CountInUseWorkVolumeLeases(ctx, store.CountInUseWorkVolumeLeasesParams{OwnerApp: "qits-ci", WorkKey: ptr("zz")})
		must(t, err)
		eq(t, "not in use", n, int64(0))

		used, err := q.UsedCountsByTargetAndSlotType(ctx)
		must(t, err)
		got := map[string]int32{}
		for _, u := range used {
			ptrEq(t, "target", u.TargetID, T)
			got[u.SlotType] = u.Cnt
		}
		if len(got) != 3 || got["WORKSPACE"] != 2 || got["RELEASE"] != 2 || got["IMAGE_BUILD"] != 1 {
			t.Fatalf("used counts = %v", got)
		}
		running, err := q.RunningLeaseCountsExcludingPreparer(ctx)
		must(t, err)
		eq(t, "rows", len(running), 1)
		ptrEq(t, "target", running[0].TargetID, T)
		eq(t, "count", running[0].Cnt, int32(4))
	})

	t.Run("images and charges", func(t *testing.T) {
		img, err := q.NewestImageBySlotType(ctx, "WORKSPACE")
		must(t, err)
		eq(t, "newest image", img, "img:3")
		img, err = q.NewestImageBySlotType(ctx, "RELEASE")
		must(t, err)
		eq(t, "release image", img, "rel:2")
		_, err = q.NewestImageBySlotType(ctx, "AGENT")
		mustNoRows(t, err)

		charges, err := q.LastGrantedCharges(ctx)
		must(t, err)
		bySlot := map[string]string{}
		for _, c := range charges {
			ptrEq(t, "target", c.TargetID, T)
			bySlot[c.SlotType] = string(c.Spec)
		}
		eq(t, "slots", len(bySlot), 4)
		jsonEq(t, []byte(bySlot["RELEASE"]), `{"image":"rel:2"}`) // preparer granted later than running
		newest, err := q.NewestGrantedChargeBySlotType(ctx)
		must(t, err)
		eq(t, "newest per slot", len(newest), 4)
		desk := 0
		for _, n := range newest {
			if n.SlotType == "desk" { // a reserved lease counts on the desk pool
				desk++
			}
			if n.SlotType == "RELEASE" {
				jsonEq(t, n.Spec, `{"image":"rel:2"}`)
			}
		}
		eq(t, "the desk pool", desk, 1)
	})
}

func TestQueriesLeaseMutations(t *testing.T) {
	q, f := newLeaseFixture(t)
	ctx := t.Context()

	t.Run("ending nudge compare and set", func(t *testing.T) {
		stamped := update(t, ctx, q, f.ending, func(p *store.UpdateLeaseParams) { p.EndingNudgedAt = ptr(at(20)) })
		timeEq(t, "stamped", stamped.EndingNudgedAt, at(20))
		n, err := q.MarkLeaseEndingNudged(ctx, store.MarkLeaseEndingNudgedParams{ID: f.ending.ID, Column2: at(20), EndingNudgedAt: ptr(at(21))})
		must(t, err)
		eq(t, "matched", n, int64(1))
		n, err = q.MarkLeaseEndingNudged(ctx, store.MarkLeaseEndingNudgedParams{ID: f.ending.ID, Column2: at(20), EndingNudgedAt: ptr(at(22))})
		must(t, err)
		eq(t, "stale expectation", n, int64(0))
		n, err = q.MarkLeaseEndingNudged(ctx, store.MarkLeaseEndingNudgedParams{ID: f.running.ID, Column2: at(20), EndingNudgedAt: ptr(at(22))})
		must(t, err)
		eq(t, "not ending", n, int64(0))
		got, err := q.GetLease(ctx, f.ending.ID)
		must(t, err)
		timeEq(t, "nudged", got.EndingNudgedAt, at(21))
	})

	t.Run("request priority", func(t *testing.T) {
		must(t, q.UpdateRequestLeasesPriority(ctx, store.UpdateRequestLeasesPriorityParams{OwnerApp: "qits-ci", WorkKey: ptr("rel-a"), Priority: 77}))
		got, err := q.GetLease(ctx, f.running.ID)
		must(t, err)
		eq(t, "priority", got.Priority, int32(77))
		other, err := q.GetLease(ctx, f.preparer.ID)
		must(t, err)
		eq(t, "others untouched", other.Priority, int32(0))

		// qits-4740: a caller that read the row before the new priority does not undo it.
		stale := f.running
		eq(t, "read before", stale.Priority, int32(0))
		eq(t, "kept", update(t, ctx, q, stale, func(*store.UpdateLeaseParams) {}).Priority, int32(77))
		must(t, q.SetLeasePriority(ctx, store.SetLeasePriorityParams{ID: stale.ID, Priority: 5}))
		got, err = q.GetLease(ctx, stale.ID)
		must(t, err)
		eq(t, "one lease", got.Priority, int32(5))
	})

	t.Run("delete ended batch", func(t *testing.T) {
		cut := at(100)
		n, err := q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: at(1), Cutoff: at(1), Batch: 10})
		must(t, err)
		eq(t, "none old enough", n, int64(0))
		// endedPrice is the newest granted charge of its target and slot type, so it is kept.
		n, err = q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: cut, Cutoff: cut, Batch: 10})
		must(t, err)
		eq(t, "deleted", n, int64(1))
		_, err = q.GetLease(ctx, f.endedPlain.ID)
		mustNoRows(t, err)
		_, err = q.GetLease(ctx, f.endedPrice.ID)
		must(t, err)
		n, err = q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: cut, Cutoff: cut, Batch: 10})
		must(t, err)
		eq(t, "second pass", n, int64(0))
	})
}

// An agent's ended leases go at their own cutoff, and what prices the next grant stays: what the
// two charge queries answer is the same before and after.
func TestQueriesAgentLeasesHaveTheirOwnRetention(t *testing.T) {
	q, ctx := openQ(t)
	a, b := mkTarget(t, ctx, q, "a").ID, mkTarget(t, ctx, q, "b").ID
	want := map[string]bool{}
	ended := func(kept bool, minute int, o leaseOpts, granted bool) {
		t.Helper()
		o.state, o.minute = "ENDED", minute
		o.spec = fmt.Sprintf(`{"image":"img:%d"}`, minute)
		l := mkLease(t, ctx, q, o)
		update(t, ctx, q, l, func(p *store.UpdateLeaseParams) {
			p.EndedAt = ptr(at(minute))
			if granted {
				p.GrantedAt = ptr(at(minute))
			}
		})
		want[l.ID] = kept
	}
	ended(false, 1, leaseOpts{target: a}, true)
	ended(true, 2, leaseOpts{target: a}, true)
	ended(false, 3, leaseOpts{target: a}, false)
	ended(false, 4, leaseOpts{target: a, reserved: true}, true)
	ended(true, 5, leaseOpts{target: a, reserved: true}, true)
	ended(false, 6, leaseOpts{}, true)
	ended(true, 7, leaseOpts{}, true) // its target is gone; it is the newest workspace price there is
	ended(true, 8, leaseOpts{target: b, slot: "RELEASE"}, true)
	ended(true, 9, leaseOpts{target: b, slot: "RELEASE"}, true) // both younger than the other cutoff
	ended(false, 10, leaseOpts{slot: "ADHOC"}, true)
	ended(true, 60, leaseOpts{}, false) // younger than the agents' cutoff
	ended(true, 61, leaseOpts{slot: "ADHOC"}, true)

	charges := func() string {
		last, err := q.LastGrantedCharges(ctx)
		must(t, err)
		newest, err := q.NewestGrantedChargeBySlotType(ctx)
		must(t, err)
		var out []string
		for _, r := range last {
			out = append(out, *r.TargetID+" "+r.SlotType+" "+string(r.Spec))
		}
		for _, r := range newest {
			out = append(out, r.SlotType+" "+string(r.Spec))
		}
		return strings.Join(out, "\n")
	}
	before := charges()
	n, err := q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: at(50), Cutoff: at(2), Batch: 100})
	must(t, err)
	eq(t, "deleted", n, int64(5))
	for id, kept := range want {
		_, err := q.GetLease(ctx, id)
		eq(t, "kept", err == nil, kept)
	}
	eq(t, "charges", charges(), before)

	n, err = q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: at(50), Cutoff: at(50), Batch: 100})
	must(t, err)
	eq(t, "releases at the other cutoff", n, int64(1))
	eq(t, "charges", charges(), before)
}
