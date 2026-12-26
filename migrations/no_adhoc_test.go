package migrations_test

import (
	"context"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/db"
)

// otherLeases is every lease of another type, whole.
const otherLeases = `select coalesce(string_agg(to_jsonb(l)::text, E'\n' order by id), '')
	from lease l where slot_type <> 'ADHOC'`

// adhocDB is a database as it stood before V0019, with leases of every type, an ADHOC lease in
// adhocState among them, and what the migration itself does with it. It answers otherLeases from
// before the migration, too.
func adhocDB(t *testing.T, adhocState string) (*db.Pool, string, error) {
	t.Helper()
	ctx := context.Background()
	pool := openEmptyDB(t)
	if _, err := db.Migrate(ctx, pool, upTo(t, 18), db.MigrateOptions{}); err != nil {
		t.Fatalf("migrate to V0018: %v", err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	const claimed = `'bob', 'cli-1', 'laptop', now(), now()`
	const none = `null, null, null, null, null`
	claim := claimed
	if adhocState == "QUEUED" {
		claim = `'bob', null, null, null, null` // it waits for its claim
	}
	for _, l := range []string{
		`'WORKSPACE', 'ENDED', null, null, ` + none,
		`'WORKSPACE', 'RUNNING', null, null, ` + none,
		`'RELEASE', 'ENDED', 1, null, ` + none,
		`'IMAGE_BUILD', 'QUEUED', 1, '{}', ` + none,
		`'ADHOC', 'ENDED', null, null, 'bob', null, null, null, null`,
		`'ADHOC', 'ENDED', null, null, ` + claimed,
		`'ADHOC', '` + adhocState + `', null, null, ` + claim,
	} {
		exec(`insert into lease (id, owner_app, owner_ref, spec, requested_at, slot_type, state, release_memory, image_build, holder, claimant, host, claimed_at, last_report_at)
			values (gen_random_uuid(), 'o', gen_random_uuid()::text, '{}', now(), ` + l + `)`)
	}
	exec(`insert into lease_exec (id, lease_id, argv, env_keys, secret_env, state, created_at) select gen_random_uuid(), id, '[]', '[]', false, 'EXITED', now() from lease`)
	exec(`insert into target_audit (id, at, actor, roles, lease_id, operation, outcome) select gen_random_uuid(), now(), 'a', 'r', id, 'LEASE_END', 'OK' from lease`)
	before := textOf(t, pool, otherLeases)
	_, err := db.Migrate(ctx, pool, upTo(t, 19), db.MigrateOptions{})
	return pool, before, err
}

func textOf(t *testing.T, pool *db.Pool, query string) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), query).Scan(&s); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return s
}

const adhocColumns = `information_schema.columns where table_name = 'lease' and column_name in ('holder', 'host', 'claimant', 'claimed_at', 'last_report_at')`

func TestTheAdhocSlotTypeGoes(t *testing.T) {
	pool, before, err := adhocDB(t, "ENDED")
	if err != nil {
		t.Fatal(err)
	}
	if now := textOf(t, pool, otherLeases); now != before {
		t.Errorf("the other leases are\n%s\nwere\n%s", now, before)
	}
	for from, want := range map[string]int{
		`lease`:        4,
		`lease_exec`:   4, // those of the ADHOC leases went with them
		`target_audit`: 7, // the audit names a lease and does not hang on it
		// A rollback to the version before needs what V0013 added.
		adhocColumns: 5,
		`pg_constraint where conname in ('ck_lease_adhoc', 'ck_lease_claim')`: 2,
		`pg_indexes where indexname = 'ix_lease_adhoc_claimed'`:               1,
		// What else hangs on lease: a new table with a foreign key to it belongs in this test.
		`pg_constraint where contype = 'f' and confrelid = 'lease'::regclass`: 1,
	} {
		if n := countOf(t, pool, from); n != want {
			t.Errorf("%s: %d, want %d", from, n, want)
		}
	}
	for slot, ok := range map[string]bool{"WORKSPACE": true, "RELEASE": true, "IMAGE_BUILD": true, "ADHOC": false} {
		columns, values := ``, ``
		if slot == "RELEASE" || slot == "IMAGE_BUILD" {
			columns, values = `, release_memory`, `, 1`
		}
		if slot == "IMAGE_BUILD" {
			columns, values = columns+`, image_build`, values+`, '{}'`
		}
		if slot == "ADHOC" {
			columns, values = `, holder`, `, 'bob'` // so that only the type is wrong with it
		}
		_, err := pool.Exec(context.Background(), `insert into lease (id, owner_app, owner_ref, spec, requested_at, state, slot_type`+columns+`)
			values (gen_random_uuid(), 'o', '`+slot+`', '{}', now(), 'QUEUED', '`+slot+`'`+values+`)`)
		if ok && err != nil {
			t.Errorf("a new %s lease: %v", slot, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "slot_type_check")) {
			t.Errorf("lease took a %s row: %v", slot, err)
		}
	}
}

func TestALiveAdhocLeaseStopsTheMigration(t *testing.T) {
	for _, state := range []string{"QUEUED", "GRANTED", "RUNNING", "EXITED", "FAILED", "ENDING"} {
		t.Run(state, func(t *testing.T) {
			pool, before, err := adhocDB(t, state)
			if err == nil || !strings.Contains(err.Error(), "ADHOC leases that are not ENDED") ||
				!strings.Contains(err.Error(), "("+state+")") || !strings.Contains(err.Error(), "A person's running workspace") {
				t.Fatalf("the migration answered %v", err)
			}
			if now := textOf(t, pool, otherLeases); now != before {
				t.Errorf("the other leases changed:\n%s\nwere\n%s", now, before)
			}
			for from, want := range map[string]int{
				`lease where slot_type = 'ADHOC'`: 3, `lease`: 7, `lease_exec`: 7, adhocColumns: 5,
				`schema_migrations where version = 19`: 0,
			} {
				if n := countOf(t, pool, from); n != want {
					t.Errorf("%s: %d, want %d", from, n, want)
				}
			}
		})
	}
}
