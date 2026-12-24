package store_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestQueriesTargetAudit(t *testing.T) {
	q, ctx := openQ(t)
	tid, other := newID(), newID()
	lid := newID()
	for i := 0; i < 3; i++ {
		p := store.InsertTargetAuditParams{
			ID: newID(), At: at(i), Actor: "alice", Roles: "qits:admin", TargetID: &tid,
			Operation: "op" + string(rune('0'+i)), Outcome: "OK",
		}
		if i == 2 {
			p.LeaseID, p.Resource, p.Args, p.Detail = &lid, ptr("/dev/x"), []byte(`{"k":1}`), ptr("why")
		}
		must(t, q.InsertTargetAudit(ctx, p))
	}
	must(t, q.InsertTargetAudit(ctx, store.InsertTargetAuditParams{
		ID: newID(), At: at(9), Actor: "bob", Roles: "r", TargetID: &other, Operation: "x", Outcome: "DENIED",
	}))

	rows, err := q.ListTargetAudit(ctx, store.ListTargetAuditParams{TargetID: &tid, Limit: 2})
	must(t, err)
	eq(t, "limited rows", len(rows), 2)
	eq(t, "newest first", rows[0].Operation, "op2")
	eq(t, "second", rows[1].Operation, "op1")
	ptrEq(t, "lease", rows[0].LeaseID, lid)
	ptrEq(t, "resource", rows[0].Resource, "/dev/x")
	ptrEq(t, "detail", rows[0].Detail, "why")
	jsonEq(t, rows[0].Args, `{"k":1}`)
	isNil(t, "lease nil", rows[1].LeaseID)
	if rows[1].Args != nil {
		t.Fatalf("args = %s, want nil", rows[1].Args)
	}
	all, err := q.ListTargetAudit(ctx, store.ListTargetAuditParams{TargetID: &tid, Limit: 10})
	must(t, err)
	eq(t, "all rows", len(all), 3)
	eq(t, "actor", all[2].Actor, "alice")
	timeEq(t, "at", &all[2].At, at(0))
}

func TestQueriesWarmImages(t *testing.T) {
	q, ctx := openQ(t)
	_, err := q.GetWarmImage(ctx, "WORKSPACE")
	mustNoRows(t, err)

	w, err := q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: "1", Image: "reg/ws:1", UpdatedAt: at(1),
	})
	must(t, err)
	eq(t, "version", w.Version, "1")
	isNil(t, "causation", w.CausationID)

	cause := newID()
	w, err = q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType: "WORKSPACE", PackageName: "qits/workspace", Version: "2", Image: "reg/ws:2", UpdatedAt: at(2), CausationID: &cause,
	})
	must(t, err)
	eq(t, "upserted version", w.Version, "2")
	ptrEq(t, "causation", w.CausationID, cause)
	_, err = q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType: "RELEASE", PackageName: "qits/workspace", Version: "2", Image: "reg/ws:2", UpdatedAt: at(2),
	})
	must(t, err)

	got, err := q.GetWarmImage(ctx, "WORKSPACE")
	must(t, err)
	eq(t, "image", got.Image, "reg/ws:2")
	timeEq(t, "updated", &got.UpdatedAt, at(2))
	list, err := q.ListWarmImages(ctx)
	must(t, err)
	eq(t, "count", len(list), 2)
}

func TestQueriesWarmImagePendingReleases(t *testing.T) {
	q, ctx := openQ(t)
	_, err := q.GetWarmImagePendingRelease(ctx, "RELEASE")
	mustNoRows(t, err)

	must(t, q.UpsertWarmImagePendingRelease(ctx, store.UpsertWarmImagePendingReleaseParams{
		SlotType: "WORKSPACE", PackageName: "p", Version: "1", QueuedAt: at(1),
	}))
	cause := newID()
	must(t, q.UpsertWarmImagePendingRelease(ctx, store.UpsertWarmImagePendingReleaseParams{
		SlotType: "WORKSPACE", PackageName: "p", Version: "2", QueuedAt: at(2), CausationID: &cause,
	}))
	must(t, q.UpsertWarmImagePendingRelease(ctx, store.UpsertWarmImagePendingReleaseParams{
		SlotType: "RELEASE", PackageName: "p", Version: "2", QueuedAt: at(3),
	}))

	got, err := q.GetWarmImagePendingRelease(ctx, "WORKSPACE")
	must(t, err)
	eq(t, "version", got.Version, "2")
	ptrEq(t, "causation", got.CausationID, cause)
	list, err := q.ListWarmImagePendingReleases(ctx)
	must(t, err)
	eq(t, "count", len(list), 2)
	eq(t, "ordered by slot", list[0].SlotType, "RELEASE")

	// A different version is not the queued one: the delete is a no-op.
	must(t, q.DeleteWarmImagePendingRelease(ctx, store.DeleteWarmImagePendingReleaseParams{SlotType: "WORKSPACE", Version: "1"}))
	_, err = q.GetWarmImagePendingRelease(ctx, "WORKSPACE")
	must(t, err)
	must(t, q.DeleteWarmImagePendingRelease(ctx, store.DeleteWarmImagePendingReleaseParams{SlotType: "WORKSPACE", Version: "2"}))
	_, err = q.GetWarmImagePendingRelease(ctx, "WORKSPACE")
	mustNoRows(t, err)
}

func TestQueriesLoginIssues(t *testing.T) {
	q, ctx := openQ(t)
	tid := newID()
	first, err := q.InsertLoginIssue(ctx, store.InsertLoginIssueParams{
		ID: newID(), Subject: "alice", Harness: "claude", TargetID: &tid, TargetName: "node-1", Issue: "expired", OpenedAt: at(2),
	})
	must(t, err)
	ptrEq(t, "target", first.TargetID, tid)
	isNil(t, "resolved", first.ResolvedAt)
	second, err := q.InsertLoginIssue(ctx, store.InsertLoginIssueParams{
		ID: newID(), Subject: "bob", Harness: "kimi", TargetName: "node-2", Issue: "absent", OpenedAt: at(1),
	})
	must(t, err)
	isNil(t, "target nil", second.TargetID)

	// One open issue per subject and harness.
	if _, err := q.InsertLoginIssue(ctx, store.InsertLoginIssueParams{
		ID: newID(), Subject: "alice", Harness: "claude", TargetName: "n", Issue: "dup", OpenedAt: at(3),
	}); err == nil {
		t.Fatal("duplicate open issue accepted")
	}

	open, err := q.ListOpenLoginIssues(ctx)
	must(t, err)
	sameSeq(t, "open by opened_at", ids(open, func(i store.LoginIssue) string { return i.ID }), []string{second.ID, first.ID})

	must(t, q.ResolveLoginIssue(ctx, store.ResolveLoginIssueParams{ID: first.ID, ResolvedAt: ptr(at(5)), Resolution: ptr("re-signed")}))
	// Resolving twice keeps the first resolution.
	must(t, q.ResolveLoginIssue(ctx, store.ResolveLoginIssueParams{ID: first.ID, ResolvedAt: ptr(at(9)), Resolution: ptr("again")}))
	open, err = q.ListOpenLoginIssues(ctx)
	must(t, err)
	sameSeq(t, "open after resolve", ids(open, func(i store.LoginIssue) string { return i.ID }), []string{second.ID})

	// With the old one resolved, the pair may open again.
	_, err = q.InsertLoginIssue(ctx, store.InsertLoginIssueParams{
		ID: newID(), Subject: "alice", Harness: "claude", TargetName: "n", Issue: "again", OpenedAt: at(6),
	})
	must(t, err)
}

func TestQueriesLoginIssueSightings(t *testing.T) {
	q, ctx := openQ(t)
	up := func(subject, harness string, minute int) {
		must(t, q.UpsertLoginIssueSighting(ctx, store.UpsertLoginIssueSightingParams{
			Subject: subject, Harness: harness, FirstReadingAt: at(minute), FirstPassAt: at(minute + 1),
		}))
	}
	up("alice", "claude", 1)
	up("alice", "claude", 50) // do nothing on conflict: the first sighting stays
	up("alice", "kimi", 2)
	up("bob", "claude", 3)

	list, err := q.ListLoginIssueSightings(ctx)
	must(t, err)
	eq(t, "count", len(list), 3)
	for _, s := range list {
		if s.Subject == "alice" && s.Harness == "claude" {
			timeEq(t, "first reading", &s.FirstReadingAt, at(1))
			timeEq(t, "first pass", &s.FirstPassAt, at(2))
		}
	}

	must(t, q.DeleteLoginIssueSighting(ctx, store.DeleteLoginIssueSightingParams{Subject: "alice", Harness: "claude"}))
	list, err = q.ListLoginIssueSightings(ctx)
	must(t, err)
	eq(t, "after delete", len(list), 2)

	must(t, q.DeleteAllLoginIssueSightings(ctx))
	list, err = q.ListLoginIssueSightings(ctx)
	must(t, err)
	eq(t, "after delete all", len(list), 0)
}
