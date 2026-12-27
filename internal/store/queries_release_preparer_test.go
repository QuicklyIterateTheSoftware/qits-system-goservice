package store_test

import (
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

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
