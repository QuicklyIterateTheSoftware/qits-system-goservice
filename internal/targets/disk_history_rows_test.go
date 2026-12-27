package targets_test

import (
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

func TestTheDiskHistoryOfATarget(t *testing.T) {
	r := leaseNewRig(t, nil, nil)
	lab, other := r.target("lab", 0), r.target("other", 0)
	r.svc.RecordUsage(r.ctx, lab, protocol.NodeUsage{DiskTotalBytes: leasePtr(100 * leaseGiB), DiskUsedBytes: leasePtr(40 * leaseGiB)})
	r.svc.RecordUsage(r.ctx, other, protocol.NodeUsage{CPUBusyPercent: leasePtr(1.0)}) // no disk

	points := func(id string) []int64 {
		t.Helper()
		h, err := r.svc.DiskHistory(r.ctx, id, time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, p := range h.Points {
			if p.TotalBytes != 100*leaseGiB || !p.At.Equal(p.At.Truncate(targets.DiskHistoryInterval)) {
				t.Errorf("point = %+v", p)
			}
			out = append(out, p.LowestFreeBytes/leaseGiB)
		}
		return out
	}
	if got := points(lab); len(got) != 1 || got[0] != 60 {
		t.Fatalf("points = %v, want the 60 GiB free", got)
	}
	if got := points(other); len(got) != 0 {
		t.Errorf("a target without disk figures has points: %v", got)
	}
	_, err := r.svc.DiskHistory(r.ctx, "00000000-0000-4000-8000-000000000999", time.Time{})
	leaseWant(t, err, 404, "")

	// The lowest of an interval stays, whatever a restarted service writes first; a target that is
	// gone is no error, or its report would be tried again for good.
	at := time.Now().UTC().Truncate(targets.DiskHistoryInterval).Add(-20 * time.Minute)
	write := func(id string, free int64, at time.Time) {
		t.Helper()
		if err := r.q.RecordTargetDiskLow(r.ctx, store.RecordTargetDiskLowParams{TargetID: id, At: at, LowestFreeBytes: free * leaseGiB, TotalBytes: 100 * leaseGiB}); err != nil {
			t.Fatal(err)
		}
	}
	for _, free := range []int64{30, 20, 25} {
		write(lab, free, at)
	}
	write("00000000-0000-4000-8000-000000000999", 1, at)
	if got := points(lab); len(got) != 2 || got[0] != 20 {
		t.Errorf("points = %v, want 20 first", got)
	}

	// Ten days, then the service deletes it.
	now := time.Now().UTC()
	write(lab, 5, now.Add(-targets.DiskHistoryKeep-time.Minute))
	write(lab, 6, now.Add(-targets.DiskHistoryKeep+time.Minute))
	r.svc.RetentionTick(r.ctx, now)
	h, err := r.svc.DiskHistory(r.ctx, lab, time.Time{})
	if err != nil || len(h.Points) != 3 || h.Points[0].LowestFreeBytes != 6*leaseGiB {
		t.Errorf("after the clean-up: %+v, %v", h, err)
	}

	if err := r.svc.DeleteTarget(r.ctx, lab); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var left int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from target_disk_history`).Scan(&left); err != nil || left != 0 {
		t.Errorf("rows of the deleted target = %d, %v", left, err)
	}
}
