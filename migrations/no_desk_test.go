package migrations_test

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

// deskDB is a database as it stood before V0018, with a target and leases of every type, a DESK
// lease in deskState among them, and what the migration itself does with it.
func deskDB(t *testing.T, deskState string) (*db.Pool, error) {
	t.Helper()
	ctx := context.Background()
	pool := openEmptyDB(t)
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`create table schema_migrations (version bigint primary key, name text not null, sha256 text not null, applied_at timestamptz not null default now())`)
	for _, m := range migs {
		if m.Version < 18 {
			exec(m.SQL)
			exec(fmt.Sprintf(`insert into schema_migrations (version, name, sha256) values (%d, '%s', '%s')`, m.Version, m.Name, m.SHA256))
		}
	}
	exec(`insert into target (id, name, slots_total, reserved_desk, max_desk, created_at) values ('00000000-0000-4000-8000-000000000001', 'lab', 1, 1, 2, now())`)
	for _, l := range []string{
		`'WORKSPACE', 'ENDED', null, false`, `'WORKSPACE', 'ENDED', null, true`, `'WORKSPACE', 'RUNNING', null, true`, `'RELEASE', 'ENDED', null, false`,
		`'IMAGE_BUILD', 'QUEUED', null, false`, `'ADHOC', 'ENDED', 'bob', false`,
		`'DESK', 'ENDED', null, false`, `'DESK', 'ENDED', null, false`, `'DESK', '` + deskState + `', null, false`,
	} {
		mb := `, null, null`
		if strings.Contains(l, "RELEASE") {
			mb = `, 1, null`
		}
		if strings.Contains(l, "IMAGE_BUILD") {
			mb = `, 1, '{}'::jsonb`
		}
		exec(`insert into lease (id, owner_app, owner_ref, spec, requested_at, slot_type, state, holder, reserved, release_memory, image_build)
			values (gen_random_uuid(), 'o', gen_random_uuid()::text, '{}', now(), ` + l + mb + `)`)
	}
	exec(`insert into lease_exec (id, lease_id, argv, env_keys, secret_env, state, created_at) select gen_random_uuid(), id, '[]', '[]', false, 'EXITED', now() from lease`)
	exec(`insert into target_audit (id, at, actor, roles, lease_id, operation, outcome) select gen_random_uuid(), now(), 'a', 'r', id, 'LEASE_END', 'OK' from lease`)
	for _, slot := range []string{"WORKSPACE", "DESK"} {
		exec(`insert into warm_image (slot_type, package_name, version, image, updated_at) values ('` + slot + `', 'qits/workspace', '1', 'r/qits/workspace:1', now())`)
		exec(`insert into warm_image_pending_release (slot_type, package_name, version, queued_at) values ('` + slot + `', 'qits/workspace', '2', now())`)
	}
	_, err = db.Migrate(ctx, pool, upTo(t, 18), db.MigrateOptions{})
	return pool, err
}

// upTo are the migrations up to a version, as files.
func upTo(t *testing.T, version int64) fs.FS {
	t.Helper()
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	out := fstest.MapFS{}
	for _, m := range migs {
		if m.Version <= version {
			out[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
		}
	}
	return out
}

func countOf(t *testing.T, pool *db.Pool, from string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from `+from).Scan(&n); err != nil {
		t.Fatalf("%s: %v", from, err)
	}
	return n
}

func TestTheDeskSlotTypeGoes(t *testing.T) {
	pool, err := deskDB(t, "ENDED")
	if err != nil {
		t.Fatal(err)
	}
	for from, want := range map[string]int{
		`lease`:                      6,
		`lease where reserved`:       2,
		`lease_exec`:                 6, // those of the DESK leases went with them
		`target_audit`:               9, // the audit names a lease and does not hang on it
		`warm_image`:                 1,
		`warm_image_pending_release`: 1,
		`target where reserved_desk = 1 and max_desk = 2`: 1,
		// What else hangs on lease: a new table with a foreign key to it belongs in this test.
		`pg_constraint where contype = 'f' and confrelid = 'lease'::regclass`: 1,
	} {
		if n := countOf(t, pool, from); n != want {
			t.Errorf("%s: %d, want %d", from, n, want)
		}
	}
	for table, columns := range map[string]string{
		"lease (id, owner_app, owner_ref, spec, requested_at, state, slot_type)":   `gen_random_uuid(), 'o', 'r', '{}', now(), 'QUEUED'`,
		"warm_image (package_name, version, image, updated_at, slot_type)":         `'p', '1', 'i', now()`,
		"warm_image_pending_release (package_name, version, queued_at, slot_type)": `'p', '1', now()`,
	} {
		if _, err := pool.Exec(context.Background(), `insert into `+table+` values (`+columns+`, 'DESK')`); err == nil || !strings.Contains(err.Error(), "slot_type_check") {
			t.Errorf("%s took a DESK row: %v", table, err)
		}
	}
}

func TestALiveDeskLeaseStopsTheMigration(t *testing.T) {
	for _, state := range []string{"QUEUED", "GRANTED", "RUNNING", "EXITED", "FAILED", "ENDING"} {
		t.Run(state, func(t *testing.T) {
			pool, err := deskDB(t, state)
			if err == nil || !strings.Contains(err.Error(), "DESK leases that are not ENDED") || !strings.Contains(err.Error(), state) {
				t.Fatalf("the migration answered %v", err)
			}
			for from, want := range map[string]int{
				`lease where slot_type = 'DESK'`: 3, `lease`: 9, `lease_exec`: 9, `warm_image`: 2, `warm_image_pending_release`: 2,
				`schema_migrations where version = 18`: 0,
			} {
				if n := countOf(t, pool, from); n != want {
					t.Errorf("%s: %d, want %d", from, n, want)
				}
			}
		})
	}
}
