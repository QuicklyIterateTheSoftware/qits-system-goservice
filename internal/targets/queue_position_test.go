package targets_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// qits-4151: a release request that yields its node (purging its work volume)
// and is later re-held must keep its original queue position (run_started_at)
// so it is not pushed to the back of the memory-growth queue behind newer
// requests.
func TestYieldedWorkVolumePreservesQueuePosition(t *testing.T) {
	a := newAdmission(t)
	// rel-older entered 10 minutes ago on workstation; rel-newer entered 5
	// minutes ago on qits-laptop (13000 MB).
	a.volume("rel-older", a.station, 10*time.Minute)
	a.volume("rel-newer", a.laptop, 5*time.Minute)

	origVol, err := a.q.GetWorkVolume(a.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: "rel-older"})
	if err != nil {
		t.Fatalf("get original volume: %v", err)
	}

	// rel-older yields workstation (even with peak_release_memory = 0) and the
	// runner reports the purged volume gone.
	if _, _, err := a.svc.PurgeWorkVolume(a.ctx, admitRelease, "rel-older", false); err != nil {
		t.Fatalf("purge rel-older: %v", err)
	}
	a.svc.OnInventory(a.ctx, a.station, protocol.Inventory{})

	// Verify zero-peak yield row does not pollute the peak estimate query.
	peaks, err := a.q.ListNewestReleaseRequestPeaks(a.ctx, store.ListNewestReleaseRequestPeaksParams{Idle: 128, Count: 20})
	if err != nil {
		t.Fatalf("list peaks: %v", err)
	}
	if len(peaks) != 0 {
		t.Fatalf("zero-peak yield polluted release_request_peak estimate: %v", peaks)
	}

	// rel-older is re-held on qits-laptop (force=true so both share the 13000 MB
	// node), AFTER rel-newer's created_at.
	reheld, created, err := a.svc.HoldWorkVolume(a.ctx, admitRelease, "rel-older", &a.laptop, true, nil)
	if err != nil || !created {
		t.Fatalf("re-hold rel-older: created=%v err=%v", created, err)
	}
	if got := allocDeref(reheld.TargetName); got != "qits-laptop" {
		t.Fatalf("re-held target = %s, want qits-laptop", got)
	}
	reheldRow, err := a.q.GetWorkVolume(a.ctx, store.GetWorkVolumeParams{OwnerApp: admitRelease, WorkKey: "rel-older"})
	if err != nil {
		t.Fatalf("get re-held row: %v", err)
	}
	if reheldRow.RunStartedAt == nil || !reheldRow.RunStartedAt.Equal(origVol.CreatedAt) {
		t.Fatalf("re-held run_started_at = %v, want %v", reheldRow.RunStartedAt, origVol.CreatedAt)
	}
	if !reheldRow.CreatedAt.After(origVol.CreatedAt.Add(5 * time.Minute)) {
		t.Fatalf("re-held created_at = %v, expected fresh timestamp for provision grace", reheldRow.CreatedAt)
	}

	// Both containers sit RUNNING at 0 MB on qits-laptop (13000 MB total) and
	// both ask to grow to 8000 MB. Only one fits; rel-older must win even
	// though rel-newer asked slightly earlier and has an older created_at on
	// this node.
	makeRunning := func(workKey, ownerRef string, askedAgo time.Duration) string {
		t.Helper()
		id := ids.New().String()
		asked := time.Now().UTC().Add(-askedAgo)
		var zero int32
		if _, err := a.q.CreateLease(a.ctx, store.CreateLeaseParams{
			ID: id, SlotType: "RELEASE", OwnerApp: admitRelease, OwnerRef: ownerRef, WorkKey: &workKey,
			State: "RUNNING", TargetID: &a.laptop, ReleaseMemory: &zero, RequestedAt: asked,
			Spec:     []byte(`{"image":"registry.qits.wohlben.eu/qits/build-images/maven:2026.1","limits":{"memory":"128m"}}`),
			SpecHash: ptrStr("h-" + ownerRef),
		}); err != nil {
			t.Fatalf("create lease %s: %v", ownerRef, err)
		}
		if _, err := a.pool.Exec(a.ctx, "update lease set granted_at=$2, started_at=$2 where id=$1", id, asked); err != nil {
			t.Fatalf("start lease %s: %v", ownerRef, err)
		}
		return id
	}
	newerLease := makeRunning("rel-newer", "rel-newer-c1", 2*time.Minute)
	olderLease := makeRunning("rel-older", "rel-older-c1", 1*time.Minute)
	// Both growth requests land in one statement: ResizeLease kicks an asynchronous allocation
	// pass, which under load could grant rel-newer before rel-older's request exists at all.
	// rel-newer asked first.
	asked := time.Now().UTC().Add(-30 * time.Second)
	if _, err := a.pool.Exec(a.ctx, `update lease set release_memory_requested = 8000,
		release_memory_requested_at = case when id = $1 then $3::timestamptz else $3::timestamptz + interval '10 seconds' end
		where id in ($1, $2)`, newerLease, olderLease, asked); err != nil {
		t.Fatalf("ask both leases to grow: %v", err)
	}

	if _, err := a.svc.Pass(a.ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	gotOlder, err := a.svc.GetLease(a.ctx, olderLease)
	if err != nil {
		t.Fatalf("get older lease: %v", err)
	}
	gotNewer, err := a.svc.GetLease(a.ctx, newerLease)
	if err != nil {
		t.Fatalf("get newer lease: %v", err)
	}
	if gotOlder.ReleaseMemory == nil || *gotOlder.ReleaseMemory != 8000 || gotOlder.ReleaseMemoryRequested != nil {
		t.Fatalf("yielded rel-older was not granted ahead of rel-newer: mem=%v req=%v detail=%v",
			gotOlder.ReleaseMemory, gotOlder.ReleaseMemoryRequested, gotOlder.Detail)
	}
	if gotNewer.ReleaseMemory != nil && *gotNewer.ReleaseMemory == 8000 {
		t.Fatalf("rel-newer jumped ahead of yielded rel-older: mem=%v req=%v",
			gotNewer.ReleaseMemory, gotNewer.ReleaseMemoryRequested)
	}
}
