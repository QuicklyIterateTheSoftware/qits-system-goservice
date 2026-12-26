package migrations_test

import (
	"context"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

// V0013 (qits-4754) keeps the leases there are, and holds ADHOC leases to their rules.
func TestAdhocLeaseMigration(t *testing.T) {
	ctx := context.Background()
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	pool := openEmptyDB(t)
	insert := `insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at) values (gen_random_uuid(), 'WORKSPACE', 'w', '1', 'RUNNING', '{}', now())`
	for _, m := range migs {
		if m.Version > 13 {
			break
		}
		if m.Version == 13 {
			if _, err := pool.Exec(ctx, insert); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply %s: %v", m.Name, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from lease where slot_type = 'WORKSPACE' and holder is null`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("old leases = %d (%v), want 1", n, err)
	}
	if _, err := pool.Exec(ctx, `insert into target (id, name, slots_total, created_at) values ('00000000-0000-4000-8000-000000000001', 'lab', 1, now())`); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	row := func(slot, columns, values string) error {
		_, err := pool.Exec(ctx, `insert into lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at`+columns+`)
			values (gen_random_uuid(), '`+slot+`', 'w', gen_random_uuid()::text, 'QUEUED', '{}', now()`+values+`)`)
		return err
	}
	const lab = `'00000000-0000-4000-8000-000000000001'`
	for _, c := range []struct {
		name, slot, columns, values string
		ok                          bool
	}{
		{"unclaimed", "ADHOC", ", holder", ", 'bob'", true},
		{"claimed", "ADHOC", ", holder, claimant, host, claimed_at, last_report_at", ", 'bob', 'c', 'h', now(), now()", true},
		{"without a holder", "ADHOC", "", "", false},
		{"half claimed", "ADHOC", ", holder, claimant", ", 'bob', 'c'", false},
		{"on a target", "ADHOC", ", holder, target_id", ", 'bob', " + lab, false},
		{"pinned", "ADHOC", ", holder, pin_target_id", ", 'bob', " + lab, false},
		{"avoiding a target", "ADHOC", ", holder, avoid_target_id", ", 'bob', " + lab, false},
		{"with release memory", "ADHOC", ", holder, release_memory", ", 'bob', 5", false},
		{"a desk with a holder", "DESK", ", holder", ", 'bob'", false},
		{"of no known type", "CI", "", "", false},
	} {
		if err := row(c.slot, c.columns, c.values); (err == nil) != c.ok {
			t.Errorf("a lease %s: err = %v, want ok %t", c.name, err, c.ok)
		}
	}
}
