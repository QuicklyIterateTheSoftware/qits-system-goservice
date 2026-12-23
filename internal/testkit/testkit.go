// Package testkit provides an isolated migrated PostgreSQL pool, fake IdP,
// fake Docker CLI, fake WebSocket runner, and wired HTTP server for tests.
package testkit

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

// Main runs the test package with an embedded Postgres lifecycle.
func Main(m *testing.M) {
	os.Exit(pgtest.Run(m))
}

// OpenDB creates a fresh database on the embedded Postgres, applies all migrations,
// and returns an open db.Pool. On t.Cleanup the pool closes and the database is dropped.
func OpenDB(t *testing.T) *db.Pool {
	t.Helper()
	ctx := context.Background()
	poolCfg, err := pgxpool.ParseConfig(pgtest.Database(t, nil))
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	pool, err := db.Open(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open test pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := migrations.Apply(ctx, pool); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return pool
}
