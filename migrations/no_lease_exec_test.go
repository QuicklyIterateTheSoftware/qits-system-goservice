package migrations_test

import (
	"context"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/db"
)

// V0022 (qits-5338) drops the commands of the leases, stored ones too, and no lease goes with them.
func TestNoLeaseExecKeepsTheLeases(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t)
	if _, err := db.Migrate(ctx, pool, upTo(t, 21), db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into lease (id, owner_app, owner_ref, spec, requested_at, slot_type, state, release_memory)
			values (gen_random_uuid(), 'qits-release', 'rel-1', '{}', now(), 'RELEASE', 'RUNNING', 1000)`,
		`insert into lease_exec (id, lease_id, argv, env_keys, secret_env, state, created_at)
			select gen_random_uuid(), id, '[]', '[]', false, 'RUNNING', now() from lease`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if _, err := db.Migrate(ctx, pool, upTo(t, 22), db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if tableExists(t, pool, "public.lease_exec") {
		t.Error("lease_exec is still there")
	}
	var leases int
	if err := pool.QueryRow(ctx, `select count(*) from lease`).Scan(&leases); err != nil || leases != 1 {
		t.Errorf("leases = %d, %v; want 1", leases, err)
	}
}
