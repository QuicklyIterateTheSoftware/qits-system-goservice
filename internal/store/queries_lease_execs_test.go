package store_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

func TestQueriesLeaseExecs(t *testing.T) {
	q, ctx := openQ(t)
	lease := mkLease(t, ctx, q, leaseOpts{state: "RUNNING"})
	other := mkLease(t, ctx, q, leaseOpts{state: "RUNNING"})

	mk := func(leaseID string, minute int, state string, startKey, workKey *string) store.LeaseExec {
		e, err := q.CreateLeaseExec(ctx, store.CreateLeaseExecParams{
			ID: newID(), LeaseID: leaseID, WorkKey: workKey, Argv: []byte(`["echo","hi"]`),
			EnvKeys: []byte(`["A","B"]`), SecretEnv: startKey != nil, Workdir: ptr("/work"),
			StartKey: startKey, State: state, CreatedAt: at(minute),
		})
		must(t, err)
		return e
	}

	e1 := mk(lease.ID, 1, "RUNNING", ptr("k1"), ptr("wk"))
	jsonEq(t, e1.Argv, `["echo","hi"]`)
	jsonEq(t, e1.EnvKeys, `["A","B"]`)
	eq(t, "secret env", e1.SecretEnv, true)
	ptrEq(t, "workdir", e1.Workdir, "/work")
	ptrEq(t, "work key", e1.WorkKey, "wk")
	isNil(t, "exit code", e1.ExitCode)
	e2 := mk(lease.ID, 2, "RUNNING", nil, nil)
	isNil(t, "start key", e2.StartKey)
	e3 := mk(lease.ID, 3, "RUNNING", ptr("k3"), ptr("wk"))
	eo := mk(other.ID, 1, "RUNNING", ptr("k1"), nil) // same start key on another lease is fine

	// The start key is unique per lease.
	if _, err := q.CreateLeaseExec(ctx, store.CreateLeaseExecParams{
		ID: newID(), LeaseID: lease.ID, Argv: []byte(`[]`), EnvKeys: []byte(`[]`), StartKey: ptr("k1"),
		State: "RUNNING", CreatedAt: at(4),
	}); err == nil {
		t.Fatal("duplicate start key accepted")
	}

	t.Run("get", func(t *testing.T) {
		got, err := q.GetLeaseExec(ctx, e1.ID)
		must(t, err)
		eq(t, "id", got.ID, e1.ID)
		timeEq(t, "created", &got.CreatedAt, at(1))
		_, err = q.GetLeaseExec(ctx, newID())
		mustNoRows(t, err)

		byKey, err := q.GetLeaseExecByStartKey(ctx, store.GetLeaseExecByStartKeyParams{LeaseID: lease.ID, StartKey: ptr("k1")})
		must(t, err)
		eq(t, "by start key", byKey.ID, e1.ID)
		_, err = q.GetLeaseExecByStartKey(ctx, store.GetLeaseExecByStartKeyParams{LeaseID: lease.ID, StartKey: ptr("nope")})
		mustNoRows(t, err)
	})

	t.Run("lists", func(t *testing.T) {
		all, err := q.ListLeaseExecs(ctx, lease.ID)
		must(t, err)
		sameSeq(t, "list", ids(all, func(e store.LeaseExec) string { return e.ID }), []string{e1.ID, e2.ID, e3.ID})
		byKey, err := q.ListLeaseExecsByStartKey(ctx, store.ListLeaseExecsByStartKeyParams{LeaseID: lease.ID, StartKey: ptr("k3")})
		must(t, err)
		sameSeq(t, "by start key", ids(byKey, func(e store.LeaseExec) string { return e.ID }), []string{e3.ID})
		running, err := q.ListRunningLeaseExecs(ctx, lease.ID)
		must(t, err)
		eq(t, "running", len(running), 3)
		forUpdate, err := q.ListRunningLeaseExecsByWorkKeyForUpdate(ctx, ptr("wk"))
		must(t, err)
		eq(t, "running by work key", len(forUpdate), 2)
		none, err := q.ListRunningLeaseExecsByWorkKeyForUpdate(ctx, ptr("zz"))
		must(t, err)
		eq(t, "no match", len(none), 0)
	})

	t.Run("update and clear start key", func(t *testing.T) {
		upd, err := q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
			ID: e1.ID, State: "EXITED", ExitCode: ptr(int32(137)), OomKilled: ptr(true), Detail: ptr("killed"),
			StartedAt: ptr(at(1)), EndedAt: ptr(at(2)),
		})
		must(t, err)
		eq(t, "state", upd.State, "EXITED")
		ptrEq(t, "exit", upd.ExitCode, 137)
		ptrEq(t, "oom", upd.OomKilled, true)
		ptrEq(t, "detail", upd.Detail, "killed")
		timeEq(t, "ended", upd.EndedAt, at(2))
		locked, err := q.GetLeaseExecForUpdate(ctx, e1.ID)
		must(t, err)
		eq(t, "for update state", locked.State, "EXITED")
		_, err = q.GetLeaseExecForUpdate(ctx, newID())
		mustNoRows(t, err)

		running, err := q.ListRunningLeaseExecs(ctx, lease.ID)
		must(t, err)
		sameSeq(t, "running after exit", ids(running, func(e store.LeaseExec) string { return e.ID }), []string{e2.ID, e3.ID})

		must(t, q.ClearLeaseExecStartKey(ctx, e1.ID))
		got, err := q.GetLeaseExec(ctx, e1.ID)
		must(t, err)
		isNil(t, "cleared start key", got.StartKey)
		_, err = q.GetLeaseExecByStartKey(ctx, store.GetLeaseExecByStartKeyParams{LeaseID: lease.ID, StartKey: ptr("k1")})
		mustNoRows(t, err)
	})

	t.Run("ended batch and delete", func(t *testing.T) {
		// e1 ended; end e3 and the other lease's exec too. The newest exec of a lease is kept
		// when keep=1, so only e1 (older than e3 on the lease) qualifies.
		_, err := q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{ID: e3.ID, State: "FAILED", EndedAt: ptr(at(5))})
		must(t, err)
		_, err = q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{ID: eo.ID, State: "CANCELLED"}) // no ended_at: created_at counts
		must(t, err)
		cut := at(60)
		got, err := q.ListEndedLeaseExecIDsBatch(ctx, store.ListEndedLeaseExecIDsBatchParams{EndedAt: &cut, Column2: 1, Limit: 10})
		must(t, err)
		sameSeq(t, "keep newest", got, []string{e1.ID})
		got, err = q.ListEndedLeaseExecIDsBatch(ctx, store.ListEndedLeaseExecIDsBatchParams{EndedAt: &cut, Column2: 0, Limit: 10})
		must(t, err)
		eq(t, "keep none", len(got), 3) // e1, e3, eo; e2 still RUNNING
		got, err = q.ListEndedLeaseExecIDsBatch(ctx, store.ListEndedLeaseExecIDsBatchParams{EndedAt: &cut, Column2: 0, Limit: 2})
		must(t, err)
		eq(t, "limited", len(got), 2)
		early := at(0)
		got, err = q.ListEndedLeaseExecIDsBatch(ctx, store.ListEndedLeaseExecIDsBatchParams{EndedAt: &early, Column2: 0, Limit: 10})
		must(t, err)
		eq(t, "nothing old enough", len(got), 0)

		n, err := q.DeleteLeaseExecsByIDs(ctx, []string{e1.ID, e3.ID, newID()})
		must(t, err)
		eq(t, "deleted", n, int64(2))
		left, err := q.ListLeaseExecs(ctx, lease.ID)
		must(t, err)
		sameSeq(t, "left", ids(left, func(e store.LeaseExec) string { return e.ID }), []string{e2.ID})
	})
}

func TestQueriesLeaseExecsCascadeWithLease(t *testing.T) {
	q, ctx := openQ(t)
	lease := mkLease(t, ctx, q, leaseOpts{state: "ENDED"})
	e, err := q.CreateLeaseExec(ctx, store.CreateLeaseExecParams{
		ID: newID(), LeaseID: lease.ID, Argv: []byte(`[]`), EnvKeys: []byte(`[]`), State: "EXITED", CreatedAt: at(1),
	})
	must(t, err)
	cut := at(60)
	if _, err := q.DeleteEndedLeasesBatch(ctx, store.DeleteEndedLeasesBatchParams{AgentCutoff: cut, Cutoff: cut, Batch: 10}); err != nil {
		t.Fatal(err)
	}
	_, err = q.GetLeaseExec(ctx, e.ID)
	mustNoRows(t, err)
}

func TestQueriesReleasePreparer(t *testing.T) {
	q, ctx := openQ(t)
	_, err := q.GetReleasePreparer(ctx)
	mustNoRows(t, err)

	p, err := q.UpsertReleasePreparer(ctx, store.UpsertReleasePreparerParams{
		OwnerApp: "qits-release", Spec: []byte(`{"image":"a"}`), SpecHash: "h1", UpdatedAt: at(1),
	})
	must(t, err)
	eq(t, "id", p.ID, int32(1))
	eq(t, "hash", p.SpecHash, "h1")
	p, err = q.UpsertReleasePreparer(ctx, store.UpsertReleasePreparerParams{
		OwnerApp: "qits-release2", Spec: []byte(`{"image":"b"}`), SpecHash: "h2", UpdatedAt: at(2),
	})
	must(t, err)
	eq(t, "owner replaced", p.OwnerApp, "qits-release2")
	got, err := q.GetReleasePreparer(ctx)
	must(t, err)
	jsonEq(t, got.Spec, `{"image":"b"}`)
	timeEq(t, "updated", &got.UpdatedAt, at(2))

	must(t, q.DeleteReleasePreparer(ctx))
	_, err = q.GetReleasePreparer(ctx)
	mustNoRows(t, err)
}
