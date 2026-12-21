package store_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestQueriesWorkVolumes(t *testing.T) {
	q, ctx := openQ(t)
	tgt := mkTarget(t, ctx, q, "n1")
	tgt2 := mkTarget(t, ctx, q, "n2")

	mk := func(owner, key, target string, peak int32, run *int) store.WorkVolume {
		p := store.CreateWorkVolumeParams{
			OwnerApp: owner, WorkKey: key, TargetID: target, VolumeName: "vol-" + key,
			CreatedAt: at(1), PeakReleaseMemory: peak,
		}
		if run != nil {
			p.RunStartedAt = ptr(at(*run))
		}
		v, err := q.CreateWorkVolume(ctx, p)
		must(t, err)
		return v
	}
	run := 7
	a := mk("qits-ci", "rel-a", tgt.ID, 100, &run)
	timeEq(t, "run started", a.RunStartedAt, at(7))
	eq(t, "peak", a.PeakReleaseMemory, int32(100))
	isNil(t, "purge", a.PurgeRequestedAt)
	b := mk("qits-ci", "rel-b", tgt.ID, 0, nil)
	isNil(t, "run started nil", b.RunStartedAt)
	c := mk("qits-ci", "ws-c", tgt.ID, 0, nil)
	d := mk("qits-release", "rel-d", tgt2.ID, 0, nil)

	t.Run("get and lists", func(t *testing.T) {
		got, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: "qits-ci", WorkKey: "rel-a"})
		must(t, err)
		eq(t, "volume", got.VolumeName, "vol-rel-a")
		locked, err := q.GetWorkVolumeForUpdate(ctx, store.GetWorkVolumeForUpdateParams{OwnerApp: "qits-ci", WorkKey: "rel-a"})
		must(t, err)
		eq(t, "for update", locked.WorkKey, "rel-a")
		_, err = q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: "x", WorkKey: "y"})
		mustNoRows(t, err)
		_, err = q.GetWorkVolumeForUpdate(ctx, store.GetWorkVolumeForUpdateParams{OwnerApp: "x", WorkKey: "y"})
		mustNoRows(t, err)

		keys := func(vs []store.WorkVolume) []string {
			return ids(vs, func(v store.WorkVolume) string { return v.OwnerApp + "/" + v.WorkKey })
		}
		all, err := q.ListAllWorkVolumes(ctx)
		must(t, err)
		sameSeq(t, "all", keys(all), []string{"qits-ci/rel-a", "qits-ci/rel-b", "qits-ci/ws-c", "qits-release/rel-d"})
		byOwner, err := q.ListWorkVolumesFiltered(ctx, store.ListWorkVolumesFilteredParams{OwnerApp: ptr("qits-release")})
		must(t, err)
		sameSeq(t, "owner filter", keys(byOwner), []string{"qits-release/rel-d"})
		byTarget, err := q.ListWorkVolumesFiltered(ctx, store.ListWorkVolumesFilteredParams{TargetID: &tgt.ID})
		must(t, err)
		eq(t, "target filter", len(byTarget), 3)
		both, err := q.ListWorkVolumesFiltered(ctx, store.ListWorkVolumesFilteredParams{OwnerApp: ptr("qits-ci"), TargetID: &tgt2.ID})
		must(t, err)
		eq(t, "no match", len(both), 0)
		unfiltered, err := q.ListWorkVolumesFiltered(ctx, store.ListWorkVolumesFilteredParams{})
		must(t, err)
		eq(t, "unfiltered", len(unfiltered), 4)

		held, err := q.ListHeldWorkVolumesByTarget(ctx, tgt.ID)
		must(t, err)
		sameSeq(t, "held", keys(held), []string{"qits-ci/rel-a", "qits-ci/rel-b", "qits-ci/ws-c"})
		rel, err := q.ListReleaseWorkVolumesByTargetForUpdate(ctx, tgt.ID)
		must(t, err)
		sameSeq(t, "release volumes", keys(rel), []string{"qits-ci/rel-a", "qits-ci/rel-b"})
		_ = c
		_ = d
	})

	t.Run("purge lost and peak", func(t *testing.T) {
		purged, err := q.UpdateWorkVolumePurgeRequested(ctx, store.UpdateWorkVolumePurgeRequestedParams{
			OwnerApp: "qits-ci", WorkKey: "rel-b", PurgeRequestedAt: ptr(at(3)),
		})
		must(t, err)
		timeEq(t, "purge requested", purged.PurgeRequestedAt, at(3))
		purging, err := q.ListPurgingWorkVolumesByTarget(ctx, tgt.ID)
		must(t, err)
		eq(t, "purging", len(purging), 1)
		eq(t, "purging key", purging[0].WorkKey, "rel-b")
		held, err := q.ListHeldWorkVolumesByTarget(ctx, tgt.ID)
		must(t, err)
		eq(t, "held shrinks", len(held), 2)

		lost, err := q.UpdateWorkVolumeLost(ctx, store.UpdateWorkVolumeLostParams{
			OwnerApp: "qits-ci", WorkKey: "rel-a", LostAt: ptr(at(4)), LostDetail: ptr("gone"),
		})
		must(t, err)
		timeEq(t, "lost at", lost.LostAt, at(4))
		ptrEq(t, "lost detail", lost.LostDetail, "gone")
		held, err = q.ListHeldWorkVolumesByTarget(ctx, tgt.ID)
		must(t, err)
		eq(t, "held after lost", len(held), 1)
		rel, err := q.ListReleaseWorkVolumesByTargetForUpdate(ctx, tgt.ID)
		must(t, err)
		eq(t, "lost excluded from release volumes", len(rel), 1)

		// The peak only ever grows.
		must(t, q.UpdateWorkVolumePeakMemory(ctx, store.UpdateWorkVolumePeakMemoryParams{OwnerApp: "qits-ci", WorkKey: "rel-a", PeakReleaseMemory: 300}))
		must(t, q.UpdateWorkVolumePeakMemory(ctx, store.UpdateWorkVolumePeakMemoryParams{OwnerApp: "qits-ci", WorkKey: "rel-a", PeakReleaseMemory: 50}))
		got, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: "qits-ci", WorkKey: "rel-a"})
		must(t, err)
		eq(t, "peak", got.PeakReleaseMemory, int32(300))
	})

	t.Run("mounted release keys", func(t *testing.T) {
		// rel-b is purging and rel-a lost: only rel-d, ws-c qualify as volumes; a RELEASE lease
		// requested at or after the volume was created mounts it.
		mkLease(t, ctx, q, leaseOpts{slot: "RELEASE", owner: "qits-release", workKey: "rel-d", state: "RUNNING", minute: 2})
		mkLease(t, ctx, q, leaseOpts{slot: "RELEASE", owner: "qits-ci", workKey: "ws-c", state: "QUEUED", minute: 0}) // before the volume
		mkLease(t, ctx, q, leaseOpts{slot: "WORKSPACE", owner: "qits-ci", workKey: "ws-c", state: "RUNNING", minute: 2})
		rows, err := q.ListMountedReleaseWorkVolumeKeys(ctx)
		must(t, err)
		eq(t, "rows", len(rows), 1)
		eq(t, "owner", rows[0].OwnerApp, "qits-release")
		eq(t, "key", rows[0].WorkKey, "rel-d")
	})

	t.Run("delete", func(t *testing.T) {
		must(t, q.DeleteWorkVolume(ctx, store.DeleteWorkVolumeParams{OwnerApp: "qits-release", WorkKey: "rel-d"}))
		_, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: "qits-release", WorkKey: "rel-d"})
		mustNoRows(t, err)
		must(t, q.DeleteWorkVolumesByTarget(ctx, tgt.ID))
		all, err := q.ListAllWorkVolumes(ctx)
		must(t, err)
		eq(t, "none left", len(all), 0)
	})
}

func TestQueriesLostWorkVolumes(t *testing.T) {
	q, ctx := openQ(t)
	t1 := mkTarget(t, ctx, q, "n1")
	t2 := mkTarget(t, ctx, q, "n2")
	up := func(target, vol, owner, key string, minute int) {
		must(t, q.UpsertLostWorkVolume(ctx, store.UpsertLostWorkVolumeParams{
			TargetID: target, VolumeName: vol, OwnerApp: owner, WorkKey: key, LostAt: at(minute),
		}))
	}
	up(t1.ID, "v1", "qits-ci", "k1", 1)
	up(t1.ID, "v1", "qits-ci", "k1", 99) // conflict: ignored
	up(t1.ID, "v2", "qits-ci", "k2", 2)
	up(t2.ID, "v3", "qits-ci", "k1", 3)

	byTarget, err := q.ListLostWorkVolumesByTarget(ctx, t1.ID)
	must(t, err)
	eq(t, "by target", len(byTarget), 2)
	for _, v := range byTarget {
		if v.VolumeName == "v1" {
			timeEq(t, "first lost_at kept", &v.LostAt, at(1))
		}
	}
	byKey, err := q.ListLostWorkVolumesByOwnerAndWorkKey(ctx, store.ListLostWorkVolumesByOwnerAndWorkKeyParams{OwnerApp: "qits-ci", WorkKey: "k1"})
	must(t, err)
	eq(t, "by key", len(byKey), 2)

	must(t, q.DeleteLostWorkVolume(ctx, store.DeleteLostWorkVolumeParams{TargetID: t1.ID, VolumeName: "v1"}))
	byTarget, err = q.ListLostWorkVolumesByTarget(ctx, t1.ID)
	must(t, err)
	eq(t, "after delete", len(byTarget), 1)

	// A lost record goes with its target.
	must(t, q.DeleteTarget(ctx, t2.ID))
	byKey, err = q.ListLostWorkVolumesByOwnerAndWorkKey(ctx, store.ListLostWorkVolumesByOwnerAndWorkKeyParams{OwnerApp: "qits-ci", WorkKey: "k1"})
	must(t, err)
	eq(t, "cascade", len(byKey), 0)
}

func TestQueriesReleaseRequestPeaks(t *testing.T) {
	q, ctx := openQ(t)
	tid := newID()
	up := func(key string, peak int32, purged int, run *int) {
		p := store.UpsertReleaseRequestPeakParams{OwnerApp: "qits-ci", WorkKey: key, TargetID: tid, PeakReleaseMemory: peak, PurgedAt: at(purged)}
		if run != nil {
			p.RunStartedAt = ptr(at(*run))
		}
		must(t, q.UpsertReleaseRequestPeak(ctx, p))
	}
	runStarted := func(key string) *time.Time {
		got, err := q.GetReleaseRequestRunStartedAt(ctx, store.GetReleaseRequestRunStartedAtParams{OwnerApp: "qits-ci", WorkKey: key})
		must(t, err)
		return got
	}
	_, err := q.GetReleaseRequestRunStartedAt(ctx, store.GetReleaseRequestRunStartedAtParams{OwnerApp: "qits-ci", WorkKey: "absent"})
	mustNoRows(t, err)

	r10, r5, r20 := 10, 5, 20
	up("a", 100, 1, nil)
	if runStarted("a") != nil {
		t.Fatal("run_started_at should be nil")
	}
	up("a", 80, 2, &r10) // null existing -> excluded value; peak keeps the greater
	timeEq(t, "set from nil", runStarted("a"), at(10))
	up("a", 90, 3, &r5) // earlier run start wins
	timeEq(t, "least", runStarted("a"), at(5))
	up("a", 90, 4, &r20)
	timeEq(t, "least keeps earlier", runStarted("a"), at(5))
	up("a", 90, 5, nil) // excluded null keeps the existing
	timeEq(t, "null keeps", runStarted("a"), at(5))

	up("b", 50, 30, nil)
	up("c", 200, 20, nil)
	up("d", 10, 40, nil) // at or under the idle hold: dropped before the count

	peaks, err := q.ListNewestReleaseRequestPeaks(ctx, store.ListNewestReleaseRequestPeaksParams{Idle: 10, Count: 10})
	must(t, err)
	// newest purged first: b(30), c(20), a(5)
	if len(peaks) != 3 || peaks[0] != 50 || peaks[1] != 200 || peaks[2] != 100 {
		t.Fatalf("peaks = %v, want [50 200 100]", peaks)
	}
	peaks, err = q.ListNewestReleaseRequestPeaks(ctx, store.ListNewestReleaseRequestPeaksParams{Idle: 10, Count: 2})
	must(t, err)
	eq(t, "limited", len(peaks), 2)

	must(t, q.DeleteOldReleaseRequestPeaks(ctx, at(25)))
	peaks, err = q.ListNewestReleaseRequestPeaks(ctx, store.ListNewestReleaseRequestPeaksParams{Idle: 0, Count: 10})
	must(t, err)
	if len(peaks) != 2 || peaks[0] != 10 || peaks[1] != 50 {
		t.Fatalf("after purge peaks = %v, want [10 50]", peaks)
	}
}
