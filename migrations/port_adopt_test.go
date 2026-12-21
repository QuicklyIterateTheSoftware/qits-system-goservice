package migrations_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-system-goservice/migrations"
)

func tableExists(t *testing.T, pool *db.Pool, table string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok); err != nil {
		t.Fatalf("probe %s: %v", table, err)
	}
	return ok
}

// A fresh database adopts nothing and gets every migration.
func TestApplyOnAFreshDatabaseRunsEverything(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t, "port_fresh")
	migs, err := db.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	n, err := migrations.Apply(ctx, pool)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if n != len(migs) {
		t.Fatalf("applied %d, want all %d", n, len(migs))
	}
	if !tableExists(t, pool, "public.target") || !tableExists(t, pool, "public.warm_image_pending_release") {
		t.Error("the schema is missing tables after a fresh Apply")
	}
}

func TestAdoptV1WithoutAProbeTableTouchesNothing(t *testing.T) {
	pool := openEmptyDB(t, "port_noprobe")
	if err := migrations.AdoptV1(context.Background(), pool, migrations.FS, "public.target"); err != nil {
		t.Fatalf("AdoptV1: %v", err)
	}
	if tableExists(t, pool, "public.schema_migrations") {
		t.Error("schema_migrations was created though there was nothing to adopt")
	}
}

func TestAdoptV1WithoutAV1MigrationSeedsNothing(t *testing.T) {
	ctx := context.Background()
	pool := openEmptyDB(t, "port_nov1")
	if _, err := pool.Exec(ctx, `CREATE TABLE probe (id int)`); err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{"V0002__later.sql": {Data: []byte("SELECT 1;")}}
	if err := migrations.AdoptV1(ctx, pool, fsys, "public.probe"); err != nil {
		t.Fatalf("AdoptV1: %v", err)
	}
	if tableExists(t, pool, "public.schema_migrations") {
		t.Error("schema_migrations was created without a V1 to seed")
	}
}

func TestAdoptV1Failures(t *testing.T) {
	ctx := context.Background()

	t.Run("migrations that do not load", func(t *testing.T) {
		pool := openEmptyDB(t, "port_badfs")
		if _, err := pool.Exec(ctx, `CREATE TABLE probe (id int)`); err != nil {
			t.Fatal(err)
		}
		fsys := fstest.MapFS{"V1__short.sql": {Data: []byte("SELECT 1;")}}
		err := migrations.AdoptV1(ctx, pool, fsys, "public.probe")
		if err == nil || !strings.Contains(err.Error(), "load migrations for adoption") {
			t.Fatalf("err = %v, want a load error", err)
		}
	})

	t.Run("a closed pool fails the probe, and Apply with it", func(t *testing.T) {
		pool := openEmptyDB(t, "port_closed")
		pool.Close()
		err := migrations.AdoptV1(ctx, pool, migrations.FS, "public.target")
		if err == nil || !strings.Contains(err.Error(), "probe public.target") {
			t.Fatalf("AdoptV1 err = %v, want a probe error", err)
		}
		if n, err := migrations.Apply(ctx, pool); err == nil || n != 0 {
			t.Fatalf("Apply = %d, %v; want the probe error", n, err)
		}
	})

	t.Run("a read-only database cannot hold schema_migrations", func(t *testing.T) {
		pool := openEmptyDB(t, "port_readonly")
		if _, err := pool.Exec(ctx, `CREATE TABLE target (id int)`); err != nil {
			t.Fatal(err)
		}
		cfg := pool.Pool.Config().Copy()
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
		ro, err := db.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer ro.Close()
		err = migrations.AdoptV1(ctx, ro, migrations.FS, "public.target")
		if err == nil || !strings.Contains(err.Error(), "ensure schema_migrations") {
			t.Fatalf("err = %v, want the schema_migrations error", err)
		}
	})

	t.Run("a schema_migrations of another shape refuses the seed", func(t *testing.T) {
		pool := openEmptyDB(t, "port_othershape")
		for _, stmt := range []string{
			`CREATE TABLE target (id int)`,
			`CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY)`,
		} {
			if _, err := pool.Exec(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		err := migrations.AdoptV1(ctx, pool, migrations.FS, "public.target")
		if err == nil || !strings.Contains(err.Error(), "seed V0001") {
			t.Fatalf("err = %v, want the seed error", err)
		}
	})
}
