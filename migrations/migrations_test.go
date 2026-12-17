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

	// Apply must adopt V0001 and run V0002 and V0003 without losing the existing target row.
	n, err := migrations.Apply(ctx, pool)
	if err != nil {
		t.Fatalf("migrations.Apply on flyway db: %v", err)
	}
	if n != 2 {
		t.Fatalf("applied %d migrations, want 2 (V0002 and V0003)", n)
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
