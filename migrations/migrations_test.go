package migrations_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

func TestMain(m *testing.M) {
	os.Exit(pgtest.Run(m))
}

func openEmptyDB(t *testing.T, name string) *db.Pool {
	t.Helper()
	ctx := context.Background()
	adminDSN := pgtest.DSN(t)
	dbName := fmt.Sprintf("mig_%s_%d", name, os.Getpid())
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+dbName); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("create test db %s: %v", dbName, err)
	}
	_ = conn.Close(ctx)

	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse admin dsn: %v", err)
	}
	u.Path = "/" + dbName
	poolCfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		t.Fatalf("parse pool config %s: %v", dbName, err)
	}
	pool, err := db.Open(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open test pool %s: %v", dbName, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestAdoptFlywaySystemAndEventstreamSchemas(t *testing.T) {
	ctx := context.Background()

	// 1. Seed a database with the existing V0001 schema (simulating Java Flyway V1-V32 without schema_migrations).
	pool := openEmptyDB(t, "flyway_system")
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if _, err := pool.Exec(ctx, migs[0].SQL); err != nil {
		t.Fatalf("seed flyway schema: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO target (id, name, client_id, created_at) VALUES ('d2616b57-95a8-4e1b-865f-c10d8225ce5d', 'localhost', 'qits-target-d2616b57-95a8-4e1b-865f-c10d8225ce5d', now())`,
	); err != nil {
		t.Fatalf("insert existing target: %v", err)
	}

	// Apply must adopt V0001 and run V0002 through latest without losing the existing target row.
	n, err := migrations.Apply(ctx, pool)
	if err != nil {
		t.Fatalf("migrations.Apply on flyway db: %v", err)
	}
	if n != len(migs)-1 {
		t.Fatalf("applied %d migrations, want %d (V0002 through latest)", n, len(migs)-1)
	}

	var name string
	var droppedAt *string
	if err := pool.QueryRow(ctx,
		`SELECT name, dropped_at::text FROM target WHERE id = 'd2616b57-95a8-4e1b-865f-c10d8225ce5d'`,
	).Scan(&name, &droppedAt); err != nil {
		t.Fatalf("query preserved target with dropped_at: %v", err)
	}
	if name != "localhost" || droppedAt != nil {
		t.Fatalf("got name=%q dropped_at=%v, want localhost / nil", name, droppedAt)
	}

	// Second Apply must be an idempotent no-op.
	n2, err := migrations.Apply(ctx, pool)
	if err != nil {
		t.Fatalf("second migrations.Apply: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("second apply ran %d migrations, want 0", n2)
	}

	// 2. Seed an eventstream database with existing tables (simulating Java Flyway V1-V6 without schema_migrations).
	esPool := openEmptyDB(t, "flyway_eventstream")
	esMigs, err := db.Load(eventstream.Migrations)
	if err != nil {
		t.Fatalf("load eventstream migrations: %v", err)
	}
	if _, err := esPool.Exec(ctx, esMigs[0].SQL); err != nil {
		t.Fatalf("seed flyway eventstream schema: %v", err)
	}
	if _, err := esPool.Exec(ctx,
		`INSERT INTO consumer_watermark (listener_id, occurred_at, event_id) VALUES ('system.targets.warm-images', now(), 'ev-1')`,
	); err != nil {
		t.Fatalf("insert existing watermark: %v", err)
	}

	if err := migrations.AdoptV1(ctx, esPool, eventstream.Migrations, "public.outbox_event"); err != nil {
		t.Fatalf("AdoptV1 eventstream: %v", err)
	}
	esn, err := db.Migrate(ctx, esPool, eventstream.Migrations, db.MigrateOptions{})
	if err != nil {
		t.Fatalf("db.Migrate eventstream after adopt: %v", err)
	}
	if esn != 0 {
		t.Fatalf("applied %d eventstream migrations, want 0", esn)
	}
	var evID string
	if err := esPool.QueryRow(ctx, `SELECT event_id FROM consumer_watermark WHERE listener_id = 'system.targets.warm-images'`).Scan(&evID); err != nil || evID != "ev-1" {
		t.Fatalf("preserved watermark = %q, err=%v", evID, err)
	}
}

// TestNoCISlotTypeClearsStoredCIState is qits-4010: V0004 removes the CI slot type. A database
// handed over with CI leases (and their execs), a CI warm image and CI reservations and maximums
// keeps everything else, and no CI lease can be stored again.
func TestNoCISlotTypeClearsStoredCIState(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t, "no_ci")
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if _, err := pool.Exec(ctx, migs[0].SQL); err != nil {
		t.Fatalf("seed V0001 schema: %v", err)
	}
	const (
		target    = "d2616b57-95a8-4e1b-865f-c10d8225ce5d"
		ciLease   = "11111111-1111-4111-8111-111111111111"
		ciExec    = "22222222-2222-4222-8222-222222222222"
		workspace = "33333333-3333-4333-8333-333333333333"
	)
	for _, stmt := range []string{
		`INSERT INTO target (id, name, created_at, reserved_ci, max_ci, reserved_workspace, max_workspace, dialback_failures)
			VALUES ('` + target + `', 'lab', now(), 2, 3, 1, 2, 1)`,
		`INSERT INTO lease (id, slot_type, owner_app, owner_ref, target_id, state, spec, requested_at, builds)
			VALUES ('` + ciLease + `', 'CI', 'qits-ci', 'run-1', '` + target + `', 'RUNNING', '{}'::jsonb, now(), true)`,
		`INSERT INTO lease_exec (id, lease_id, argv, env_keys, secret_env, state, created_at)
			VALUES ('` + ciExec + `', '` + ciLease + `', '[]'::jsonb, '[]'::jsonb, false, 'RUNNING', now())`,
		`INSERT INTO lease (id, slot_type, owner_app, owner_ref, target_id, state, spec, requested_at)
			VALUES ('` + workspace + `', 'WORKSPACE', 'qits-workspaces-goservice', '17', '` + target + `', 'RUNNING', '{}'::jsonb, now())`,
		`INSERT INTO warm_image (slot_type, package_name, version, image, updated_at)
			VALUES ('CI', 'qits/qits-ci-runner', '1', 'registry/qits/qits-ci-runner:1', now()),
			       ('WORKSPACE', 'qits/qits-workspace', '1', 'registry/qits/qits-workspace:1', now())`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	if _, err := migrations.Apply(ctx, pool); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}

	count := func(query string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM lease WHERE slot_type = 'CI'`); n != 0 {
		t.Errorf("CI leases left: %d", n)
	}
	if n := count(`SELECT count(*) FROM lease_exec WHERE id = '` + ciExec + `'`); n != 0 {
		t.Errorf("CI lease execs left: %d", n)
	}
	if n := count(`SELECT count(*) FROM lease WHERE id = '` + workspace + `'`); n != 1 {
		t.Errorf("workspace leases left: %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM warm_image WHERE slot_type = 'CI'`); n != 0 {
		t.Errorf("CI warm images left: %d", n)
	}
	if n := count(`SELECT count(*) FROM warm_image WHERE slot_type = 'WORKSPACE'`); n != 1 {
		t.Errorf("workspace warm images left: %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.columns
			WHERE (table_name = 'target' AND column_name IN ('reserved_ci', 'max_ci', 'dialback_failures', 'dialback_failed_at'))
			   OR (table_name = 'lease' AND column_name = 'builds')`); n != 0 {
		t.Errorf("CI columns left: %d", n)
	}
	if n := count(`SELECT reserved_workspace + coalesce(max_workspace, 0) FROM target WHERE id = '` + target + `'`); n != 3 {
		t.Errorf("workspace reservation + maximum = %d, want 3", n)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at)
			VALUES ('44444444-4444-4444-8444-444444444444', 'CI', 'qits-ci', 'run-2', 'QUEUED', '{}'::jsonb, now())`); err == nil {
		t.Error("a CI lease was stored after V0004")
	}
}

// TestNoAgentSlotTypeClearsStoredAgentState is qits-4213: V0007 removes the AGENT slot type. A
// database with AGENT leases (and their execs), an AGENT warm image and AGENT reservations and
// maximums keeps everything else, and no AGENT lease can be stored again.
func TestNoAgentSlotTypeClearsStoredAgentState(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t, "no_agent")
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	// Apply V0001..V0006 so the database sits right before V0007.
	for i := 0; i < 6; i++ {
		if _, err := pool.Exec(ctx, migs[i].SQL); err != nil {
			t.Fatalf("seed %s: %v", migs[i].Name, err)
		}
	}
	const (
		target     = "d2616b57-95a8-4e1b-865f-c10d8225ce5d"
		agentLease = "11111111-1111-4111-8111-111111111112"
		agentExec  = "22222222-2222-4222-8222-222222222223"
		workspace  = "33333333-3333-4333-8333-333333333334"
	)
	for _, stmt := range []string{
		`INSERT INTO target (id, name, created_at, reserved_agent, max_agent, reserved_workspace, max_workspace, reserved_desk, max_desk)
			VALUES ('` + target + `', 'lab', now(), 2, 3, 1, 2, 1, 4)`,
		`INSERT INTO lease (id, slot_type, owner_app, owner_ref, target_id, state, spec, requested_at)
			VALUES ('` + agentLease + `', 'AGENT', 'qits-agents', 'agent-1', '` + target + `', 'RUNNING', '{}'::jsonb, now())`,
		`INSERT INTO lease_exec (id, lease_id, argv, env_keys, secret_env, state, created_at)
			VALUES ('` + agentExec + `', '` + agentLease + `', '[]'::jsonb, '[]'::jsonb, false, 'RUNNING', now())`,
		`INSERT INTO lease (id, slot_type, owner_app, owner_ref, target_id, state, spec, requested_at)
			VALUES ('` + workspace + `', 'WORKSPACE', 'qits-workspaces-goservice', '17', '` + target + `', 'RUNNING', '{}'::jsonb, now())`,
		`INSERT INTO warm_image (slot_type, package_name, version, image, updated_at)
			VALUES ('AGENT', 'qits/agent', '1', 'registry/qits/agent:1', now()),
			       ('WORKSPACE', 'qits/qits-workspace', '1', 'registry/qits/qits-workspace:1', now())`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	if _, err := pool.Exec(ctx, migs[6].SQL); err != nil {
		t.Fatalf("apply %s: %v", migs[6].Name, err)
	}

	count := func(query string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM lease WHERE slot_type = 'AGENT'`); n != 0 {
		t.Errorf("AGENT leases left: %d", n)
	}
	if n := count(`SELECT count(*) FROM lease_exec WHERE id = '` + agentExec + `'`); n != 0 {
		t.Errorf("AGENT lease execs left: %d", n)
	}
	if n := count(`SELECT count(*) FROM lease WHERE id = '` + workspace + `'`); n != 1 {
		t.Errorf("workspace leases left: %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM warm_image WHERE slot_type = 'AGENT'`); n != 0 {
		t.Errorf("AGENT warm images left: %d", n)
	}
	if n := count(`SELECT count(*) FROM warm_image WHERE slot_type = 'WORKSPACE'`); n != 1 {
		t.Errorf("workspace warm images left: %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'target' AND column_name IN ('reserved_agent', 'max_agent')`); n != 0 {
		t.Errorf("AGENT columns left: %d", n)
	}
	if n := count(`SELECT reserved_workspace + coalesce(max_workspace, 0) + reserved_desk + coalesce(max_desk, 0) FROM target WHERE id = '` + target + `'`); n != 8 {
		t.Errorf("workspace+desk reservation + maximum = %d, want 8", n)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO lease (id, slot_type, owner_app, owner_ref, state, spec, requested_at)
			VALUES ('44444444-4444-4444-8444-444444444445', 'AGENT', 'qits-agents', 'agent-2', 'QUEUED', '{}'::jsonb, now())`); err == nil {
		t.Error("an AGENT lease was stored after V0007")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO warm_image (slot_type, package_name, version, image, updated_at)
			VALUES ('AGENT', 'qits/agent', '2', 'registry/qits/agent:2', now())`); err == nil {
		t.Error("an AGENT warm image was stored after V0007")
	}
}

// TestTheDeskWarmImageCatchesUpToTheWorkspaceImage is qits-4309: V0011 moves the DESK warm image
// from the retired qits/project-agent to the newest qits/workspace the WORKSPACE row holds, and
// drops a queued qits/project-agent release. A DESK row already at the same or a newer
// qits/workspace is not moved back.
func TestTheDeskWarmImageCatchesUpToTheWorkspaceImage(t *testing.T) {
	ctx := context.Background()
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	idx := -1
	for i, m := range migs {
		if m.Version == 11 {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no V0011")
	}
	seed := func(t *testing.T, name string, stmts ...string) *db.Pool {
		t.Helper()
		pool := openEmptyDB(t, name)
		for i := 0; i < idx; i++ {
			if _, err := pool.Exec(ctx, migs[i].SQL); err != nil {
				t.Fatalf("seed %s: %v", migs[i].Name, err)
			}
		}
		for _, stmt := range stmts {
			if _, err := pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("seed: %v\n%s", err, stmt)
			}
		}
		if _, err := pool.Exec(ctx, migs[idx].SQL); err != nil {
			t.Fatalf("apply %s: %v", migs[idx].Name, err)
		}
		return pool
	}
	desk := func(t *testing.T, pool *db.Pool) (pkg, ver, image string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT package_name, version, image FROM warm_image WHERE slot_type = 'DESK'`).Scan(&pkg, &ver, &image); err != nil {
			t.Fatalf("DESK warm image: %v", err)
		}
		return
	}

	t.Run("the stale project-agent row moves to the workspace image", func(t *testing.T) {
		// The table as it stood on 2026-12-20.
		pool := seed(t, "desk_catch_up",
			`INSERT INTO warm_image (slot_type, package_name, version, image, updated_at) VALUES
				('WORKSPACE', 'qits/workspace', '2026.1220.194722', 'registry.qits.wohlben.eu/qits/workspace:2026.1220.194722', now()),
				('DESK', 'qits/project-agent', '2026.1220.154118', 'registry.qits.wohlben.eu/qits/project-agent:2026.1220.154118', now())`,
			`INSERT INTO warm_image_pending_release (slot_type, package_name, version, queued_at)
				VALUES ('DESK', 'qits/project-agent', '2026.1220.160000', now())`,
		)
		if pkg, ver, img := desk(t, pool); pkg != "qits/workspace" || ver != "2026.1220.194722" ||
			img != "registry.qits.wohlben.eu/qits/workspace:2026.1220.194722" {
			t.Fatalf("DESK = %s %s %s, want the WORKSPACE image", pkg, ver, img)
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM warm_image_pending_release`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("pending releases left = %d (err %v), want 0", n, err)
		}
	})

	t.Run("a desk row already newer is not moved back", func(t *testing.T) {
		pool := seed(t, "desk_newer",
			`INSERT INTO warm_image (slot_type, package_name, version, image, updated_at) VALUES
				('WORKSPACE', 'qits/workspace', '2026.920.120127', 'r/qits/workspace:2026.920.120127', now()),
				('DESK', 'qits/workspace', '2026.1220.194722', 'r/qits/workspace:2026.1220.194722', now())`,
		)
		if _, ver, _ := desk(t, pool); ver != "2026.1220.194722" {
			t.Fatalf("DESK version = %s, want 2026.1220.194722 kept", ver)
		}
	})

	t.Run("no workspace row leaves the desk without one", func(t *testing.T) {
		pool := seed(t, "desk_empty")
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM warm_image`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("warm images = %d (err %v), want 0", n, err)
		}
	})
}
