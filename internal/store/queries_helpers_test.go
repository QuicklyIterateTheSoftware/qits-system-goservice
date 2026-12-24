package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

var idSeq atomic.Int64

// newID returns a fresh, well-formed uuid string.
func newID() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", idSeq.Add(1))
}

// base is a fixed, microsecond-aligned UTC instant the tests offset from.
var base = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func at(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }

func ptr[T any](v T) *T { return &v }

func openQ(t *testing.T) (*store.Queries, context.Context) {
	t.Helper()
	pool := testkit.OpenDB(t)
	return store.New(pool.Pool), context.Background()
}

// openPool is openQ plus the pool, for the tests that need a transaction.
func openPool(t *testing.T) (*pgxpool.Pool, *store.Queries, context.Context) {
	t.Helper()
	pool := testkit.OpenDB(t)
	return pool.Pool, store.New(pool.Pool), context.Background()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustNoRows(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("want pgx.ErrNoRows, got %v", err)
	}
}

func jsonEq(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got is not json: %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("bad want: %v", err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("json = %s, want %s", got, want)
	}
}

func timeEq(t *testing.T, name string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func eq[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func ptrEq[T comparable](t *testing.T, name string, got *T, want T) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func isNil[T any](t *testing.T, name string, got *T) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %v, want nil", name, *got)
	}
}

func ids[T any](rows []T, id func(T) string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = id(r)
	}
	return out
}

func leaseIDs(rows []store.Lease) []string {
	return ids(rows, func(l store.Lease) string { return l.ID })
}

func sameSeq(t *testing.T, name string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func mkTarget(t *testing.T, ctx context.Context, q *store.Queries, name string) store.Target {
	t.Helper()
	tg, err := q.CreateTarget(ctx, store.CreateTargetParams{
		ID: newID(), Name: name, SlotsTotal: 4, CreatedAt: at(0),
	})
	must(t, err)
	return tg
}

// leaseOpts builds a lease; the zero value is a queued WORKSPACE lease.
type leaseOpts struct {
	slot, state, owner, workKey, role, target string
	prio                                      int32
	minute                                    int
	spec                                      string
	detail                                    *string
	reserved                                  bool
}

func mkLease(t *testing.T, ctx context.Context, q *store.Queries, o leaseOpts) store.Lease {
	t.Helper()
	if o.slot == "" {
		o.slot = "WORKSPACE"
	}
	if o.state == "" {
		o.state = "QUEUED"
	}
	if o.owner == "" {
		o.owner = "qits-ci"
	}
	if o.spec == "" {
		o.spec = `{"image":"img:default"}`
	}
	p := store.CreateLeaseParams{
		ID: newID(), SlotType: o.slot, OwnerApp: o.owner, OwnerRef: "ref-" + newID(),
		Priority: o.prio, State: o.state, Spec: []byte(o.spec), Detail: o.detail,
		RequestedAt: at(o.minute), Reserved: o.reserved,
	}
	if o.slot == "ADHOC" {
		p.Holder = ptr("bob")
	}
	if o.workKey != "" {
		p.WorkKey = &o.workKey
	}
	if o.role != "" {
		p.Role = &o.role
	}
	if o.target != "" {
		p.TargetID = &o.target
	}
	if o.slot == "RELEASE" || o.slot == "IMAGE_BUILD" {
		p.ReleaseMemory = ptr(int32(512))
	}
	if o.slot == "IMAGE_BUILD" {
		p.ImageBuild = []byte(`{"repo":"x"}`)
	}
	l, err := q.CreateLease(ctx, p)
	must(t, err)
	return l
}

// updateParams copies a lease into the full UpdateLease parameter set.
func updateParams(l store.Lease) store.UpdateLeaseParams {
	return store.UpdateLeaseParams{
		ID: l.ID, TargetID: l.TargetID, AvoidTargetID: l.AvoidTargetID,
		State: l.State, Spec: l.Spec, SpecHash: l.SpecHash, ExitCode: l.ExitCode, Detail: l.Detail,
		GrantedAt: l.GrantedAt, StartedAt: l.StartedAt, EndedAt: l.EndedAt, EndingSince: l.EndingSince,
		EndingNudgedAt: l.EndingNudgedAt, OomKills: l.OomKills, OomEvents: l.OomEvents,
		MemoryPeakBytes: l.MemoryPeakBytes, OomKilled: l.OomKilled, Resolvers: l.Resolvers,
		ResolversStale: l.ResolversStale, Generation: l.Generation, ReleaseMemory: l.ReleaseMemory,
		ReleaseMemoryRequested: l.ReleaseMemoryRequested, ReleaseMemoryRequestedAt: l.ReleaseMemoryRequestedAt,
		MemoryLimitBytes: l.MemoryLimitBytes, Digest: l.Digest, MemoryGeneration: l.MemoryGeneration,
		MemoryLimitGeneration: l.MemoryLimitGeneration,
	}
}

func update(t *testing.T, ctx context.Context, q *store.Queries, l store.Lease, mod func(*store.UpdateLeaseParams)) store.Lease {
	t.Helper()
	p := updateParams(l)
	mod(&p)
	out, err := q.UpdateLease(ctx, p)
	must(t, err)
	return out
}
