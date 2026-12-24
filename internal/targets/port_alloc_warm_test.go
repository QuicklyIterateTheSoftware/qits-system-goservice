package targets_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// WarmImagesTest, and the warm images' failures: what a released slot image does to the warm image
// of each slot it warms, and what the service answers when the database refuses it.

// allocRefuse installs a trigger that refuses ops ("insert or update", "delete") on table, so a
// read of the table still answers while the write the code under test makes fails.
func (f *offlineFleet) allocRefuse(table, ops string) {
	f.t.Helper()
	f.allocExec(`create or replace function alloc_refuse() returns trigger language plpgsql as
		$$ begin raise exception 'refused by the test'; end $$`)
	f.allocExec(`create trigger alloc_refuse_` + table + ` before ` + ops + ` on ` + table +
		` for each row execute function alloc_refuse()`)
}

func (f *offlineFleet) allocAllow(table string) {
	f.t.Helper()
	f.allocExec(`drop trigger alloc_refuse_` + table + ` on ` + table)
}

func TestAllocAReleasedImageNoWarmSlotNamesIsFoundOnTheLeasesThatRunIt(t *testing.T) {
	f := newOfflineFleet(t)
	// qits/workspace warms WORKSPACE: never unmapped.
	if st, ok := f.svc.SlotImageUnmapped(f.ctx, "qits/workspace"); ok {
		t.Fatalf("qits/workspace is mapped, not %s", st)
	}
	if _, ok := f.svc.SlotImageUnmapped(f.ctx, "qits/project-agent"); ok {
		t.Fatal("no lease runs qits/project-agent")
	}
	f.allocLease(allocLeaseSpec{slot: "WORKSPACE", owner: "qits-workspaces", ownerRef: "d", state: "QUEUED",
		spec: `{"image":"registry.qits.wohlben.eu/qits/project-agent:2026.1220.154118"}`})
	if st, ok := f.svc.SlotImageUnmapped(f.ctx, "qits/project-agent"); !ok || st != targets.SlotWorkspace {
		t.Fatalf("the workspaces run it: %s %v", st, ok)
	}
	// A digest, and no registry host, still name the repository.
	f.allocLease(allocLeaseSpec{slot: "WORKSPACE", owner: "qits-workspaces", ownerRef: "w", state: "QUEUED",
		spec: `{"image":"qits/other@sha256:0123"}`})
	if st, ok := f.svc.SlotImageUnmapped(f.ctx, "qits/other"); !ok || st != targets.SlotWorkspace {
		t.Fatalf("the workspaces run it: %s %v", st, ok)
	}
	if _, ok := f.svc.SlotImageUnmapped(f.ctx, "qits/nothing"); ok {
		t.Fatal("no lease runs qits/nothing")
	}
}

func TestAllocAWarmImageIsListedOnceItMoved(t *testing.T) {
	f := newOfflineFleet(t)
	if err := f.svc.OnSoftwareRelease(f.ctx, "qits/workspace", "2026.1220.194722", nil); err != nil {
		t.Fatal(err)
	}
	views, err := f.svc.ListWarmImages(f.ctx)
	if err != nil || len(views) != 1 || views[0].SlotType.String() != "WORKSPACE" {
		t.Fatalf("%+v %v", views, err)
	}
	for _, v := range views {
		if v.PackageName != "qits/workspace" || v.Version != "2026.1220.194722" ||
			v.Image != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" || v.UpdatedAt.IsZero() {
			t.Fatalf("%+v", v)
		}
	}
}

// What a version that still warmed DESK left behind (qits-4856): its row is neither listed nor
// moved, and a release it queued for it is dropped.
func TestAllocTheRetiredDeskRowWarmsNothing(t *testing.T) {
	f := newOfflineFleet(t)
	f.allocExec(`insert into warm_image (slot_type, package_name, version, image, updated_at) values ('DESK', 'qits/workspace', '2026.1', 'registry/qits/workspace:2026.1', now())`)
	f.allocExec(`insert into warm_image_pending_release (slot_type, package_name, version, queued_at) values ('DESK', 'qits/workspace', '2026.2', now())`)
	if moved, err := f.svc.FlushWarmReleases(f.ctx); err != nil || moved != 0 {
		t.Fatalf("moved %d %v", moved, err)
	}
	if pending, err := f.q.ListWarmImagePendingReleases(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("still queued: %v %v", pending, err)
	}
	if row, err := f.q.GetWarmImage(f.ctx, "DESK"); err != nil || row.Version != "2026.1" {
		t.Fatalf("the row moved: %+v %v", row, err)
	}
	if views, err := f.svc.ListWarmImages(f.ctx); err != nil || len(views) != 0 {
		t.Fatalf("listed: %+v %v", views, err)
	}
}

func TestAllocAVersionSegmentThatIsNoNumberComparesAsText(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"2026.1220.rc1", "2026.1220.rc2", -1},
		{"2026.1220.rc2", "2026.1220.rc1", 1},
		{"2026.x", "2026.1", 1},
		{"2026.beta.1", "2026.beta.2", -1},
		{"2026.beta", "2026.beta", 0},
	} {
		if got := targets.CompareCalver(c.a, c.b); got != c.want {
			t.Errorf("CompareCalver(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestAllocAQueuedReleaseOfARetiredSlotTypeIsLeftAlone(t *testing.T) {
	f := newOfflineFleet(t)
	f.allocExec("alter table warm_image_pending_release drop constraint warm_image_pending_release_slot_type_check")
	f.allocExec("insert into warm_image_pending_release (slot_type, package_name, version, queued_at) values ('AGENT', 'qits/project-agent', '2026.1', now())")
	moved, err := f.svc.FlushWarmReleases(f.ctx)
	if err != nil || moved != 0 {
		t.Fatalf("moved %d %v", moved, err)
	}
	if rows, _ := f.svc.ListWarmImages(f.ctx); len(rows) != 0 {
		t.Fatalf("a retired slot warms nothing: %+v", rows)
	}
}

// TestAllocWhatTheWarmImagesAnswerWhenTheDatabaseFailsThem: every failure is returned, never taken
// for a release that moved nothing.
func TestAllocWhatTheWarmImagesAnswerWhenTheDatabaseFailsThem(t *testing.T) {
	const v1, v2 = "2026.1220.100000", "2026.1220.200000"
	f := newOfflineFleet(t)

	f.allocExec("alter table warm_image rename to warm_image_x")
	if err := f.svc.OnSoftwareRelease(f.ctx, "qits/workspace", v1, nil); err == nil {
		t.Error("OnSoftwareRelease without warm_image")
	}
	if kept, err := f.svc.QueueWarmRelease(f.ctx, "qits/workspace", v1, nil); err != nil || !kept {
		t.Fatalf("queueing needs no warm_image: %v %v", kept, err)
	}
	if _, err := f.svc.FlushWarmReleases(f.ctx); err == nil {
		t.Error("FlushWarmReleases without warm_image")
	}
	f.allocExec("alter table warm_image_x rename to warm_image")

	f.allocRefuse("warm_image", "insert or update")
	if err := f.svc.OnSoftwareRelease(f.ctx, "qits/workspace", v1, nil); err == nil {
		t.Error("OnSoftwareRelease whose write is refused")
	}
	f.allocAllow("warm_image")

	f.allocRefuse("warm_image_pending_release", "delete")
	if moved, err := f.svc.FlushWarmReleases(f.ctx); err == nil || moved != 1 {
		t.Errorf("a flush whose delete is refused: moved %d, %v", moved, err)
	}
	f.allocAllow("warm_image_pending_release")

	f.allocRefuse("warm_image_pending_release", "insert or update")
	if kept, err := f.svc.QueueWarmRelease(f.ctx, "qits/workspace", v2, nil); err == nil || kept {
		t.Errorf("queueing whose write is refused: %v %v", kept, err)
	}
	f.allocAllow("warm_image_pending_release")

	f.allocExec("alter table warm_image_pending_release rename to wipr_x")
	if _, err := f.svc.QueueWarmRelease(f.ctx, "qits/workspace", v2, nil); err == nil {
		t.Error("QueueWarmRelease without its table")
	}
	if _, err := f.svc.FlushWarmReleases(f.ctx); err == nil {
		t.Error("FlushWarmReleases without its table")
	}
	f.allocExec("alter table wipr_x rename to warm_image_pending_release")

	// Restored, the queued release finishes: the refused flush had moved WORKSPACE and stopped at
	// its delete, so only the delete is left; nothing was lost on the way.
	if moved, err := f.svc.FlushWarmReleases(f.ctx); err != nil || moved != 0 {
		t.Fatalf("already moved: %d %v", moved, err)
	}
	if rows, _ := f.svc.ListWarmImages(f.ctx); len(rows) != 1 || rows[0].Version != v1 {
		t.Fatalf("%+v", rows)
	}
}
