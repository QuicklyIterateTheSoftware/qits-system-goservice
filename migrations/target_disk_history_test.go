package migrations_test

import (
	"context"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/db"
)

// V0023 (qits-5566) adds a table and touches no other; a target takes its rows with it. The version
// before it starts on the new schema, for a rollback.
func TestTheDiskHistoryGoesWithItsTarget(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t)
	if _, err := db.Migrate(ctx, pool, upTo(t, 22), db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into target (id, name, created_at) values (gen_random_uuid(), 'lab', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx, pool, upTo(t, 23), db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, pool, "target"); n != 1 {
		t.Fatalf("targets = %d, want 1", n)
	}
	if _, err := pool.Exec(ctx, `insert into target_disk_history select id, now(), 1, 2 from target`); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Migrate(ctx, pool, upTo(t, 22), db.MigrateOptions{}); err != nil || n != 0 {
		t.Errorf("the version before it = %d, %v", n, err)
	}
	if _, err := pool.Exec(ctx, `delete from target`); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, pool, "target_disk_history"); n != 0 {
		t.Errorf("rows of a deleted target = %d", n)
	}
}
