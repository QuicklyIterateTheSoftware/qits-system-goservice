package store_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

const chargedAs = "(case when reserved then 'desk' else slot_type end)::text"

// TestQueriesChargesChooseAsTheSortOfWholeLeasesDid holds the two charge queries, which choose the
// ids first (qits-5595), to the rows and the order of sorting the leases together with their spec.
func TestQueriesChargesChooseAsTheSortOfWholeLeasesDid(t *testing.T) {
	pool, q, ctx := openPool(t)
	same := func(name string, wantLast, wantNewest int) {
		t.Helper()
		last, err := q.LastGrantedCharges(ctx)
		must(t, err)
		var got []string
		for _, r := range last {
			got = append(got, fmt.Sprint(*r.TargetID, " ", r.SlotType, " ", string(r.Spec)))
		}
		was := chargeRows(t, ctx, pool, `select distinct on (target_id, `+chargedAs+`) target_id::text || ' ' || `+chargedAs+` || ' ' || spec::text
			from lease where target_id is not null and granted_at is not null
			order by target_id, `+chargedAs+`, granted_at desc, id desc`)
		if len(got) != wantLast || !reflect.DeepEqual(got, was) {
			t.Errorf("%s: last charges, want %d:\n%v\nbefore:\n%v", name, wantLast, got, was)
		}
		newest, err := q.NewestGrantedChargeBySlotType(ctx)
		must(t, err)
		got = nil
		for _, r := range newest {
			got = append(got, r.SlotType+" "+string(r.Spec))
		}
		was = chargeRows(t, ctx, pool, `select distinct on (`+chargedAs+`) `+chargedAs+` || ' ' || spec::text
			from lease where granted_at is not null
			order by `+chargedAs+`, granted_at desc, id desc`)
		if len(got) != wantNewest || !reflect.DeepEqual(got, was) {
			t.Errorf("%s: newest charges, want %d:\n%v\nbefore:\n%v", name, wantNewest, got, was)
		}
	}
	n := 0
	lease := func(target, slot, state string, reserved bool, granted int) {
		t.Helper()
		n++
		l := mkLease(t, ctx, q, leaseOpts{target: target, slot: slot, state: state, reserved: reserved, minute: n, spec: fmt.Sprintf(`{"n":%d}`, n)})
		if granted > 0 {
			update(t, ctx, q, l, func(p *store.UpdateLeaseParams) { p.GrantedAt = ptr(at(granted)) })
		}
	}

	same("no lease", 0, 0)
	a := mkTarget(t, ctx, q, "a").ID
	lease(a, "RELEASE", "QUEUED", false, 0)
	same("none granted", 0, 0)
	lease(a, "RELEASE", "RUNNING", false, 5)
	same("one target, one lease", 1, 1)
	for range 3 {
		lease(a, "RELEASE", "RUNNING", false, 5) // granted at the same moment: the id decides
	}
	same("a tie", 1, 1)

	all := []string{"", a, mkTarget(t, ctx, q, "b").ID, mkTarget(t, ctx, q, "c").ID, mkTarget(t, ctx, q, "d").ID}
	for i := range 120 {
		slot, reserved := []string{"RELEASE", "IMAGE_BUILD", "WORKSPACE", "WORKSPACE"}[i%4], i%4 == 3
		// Every moment is shared by several leases, also of one target and pool.
		lease(all[i%5], slot, []string{"RUNNING", "ENDED", "ENDED"}[i%3], reserved, 10+i/45)
	}
	same("many targets, ended leases, ties", 16, 4)
}

func chargeRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, sql)
	must(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		must(t, rows.Scan(&s))
		out = append(out, s)
	}
	must(t, rows.Err())
	return out
}
