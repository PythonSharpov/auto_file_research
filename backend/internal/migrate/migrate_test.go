package migrate_test

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/migrate"
	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

func exec(t *testing.T, db *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func loadLegacy(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	for _, file := range []string{"0001.sql", "testdata/archive.sql"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, db, string(b))
	}
}

func str(t *testing.T, db *pgxpool.Pool, sql string) string {
	t.Helper()
	var value string
	if err := db.QueryRow(t.Context(), sql).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// G01: two setups may overlap on a fresh PostgreSQL instance.
func TestConcurrentSetup(t *testing.T) {
	db := testdb.Empty(t)
	ctx := t.Context()
	if migrate.Check(ctx, db) == nil {
		t.Fatal("empty database reported ready")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := migrate.Up(ctx, db); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := migrate.Check(ctx, db); err != nil {
		t.Fatal(err)
	}
	if got := str(t, db, "SELECT string_agg(version,',' ORDER BY version) FROM schema_migrations"); got != "0001,0002,0003,0004,0005,0006,0007" {
		t.Fatal(got)
	}
}

// Capture old values across upgrade, omitting only the columns introduced in 0002.
const oldRows = `SELECT jsonb_build_array(
    (SELECT jsonb_agg(f ORDER BY sha256) FROM files f),
    (SELECT jsonb_agg(to_jsonb(b)-'actor_id'-'actor_login' ORDER BY batch_id) FROM batches b),
    (SELECT jsonb_agg(i ORDER BY batch_id,position) FROM batch_items i),
    (SELECT jsonb_agg(w ORDER BY name) FROM watch_entries w),
    (SELECT jsonb_agg(to_jsonb(r)-'requested_by' ORDER BY run_id) FROM runs r),
    (SELECT jsonb_agg(jsonb_build_array(run_id,attempt,lease_until) ORDER BY run_id) FROM jobs)
)::text`

// G02: adopted and fresh catalogs must be equal, including grants verified in infra/verify.sql.
func TestAdoptLegacy(t *testing.T) {
	db := testdb.Empty(t)
	loadLegacy(t, db)
	before := str(t, db, oldRows)
	for range 2 {
		if err := migrate.Up(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		if got := str(t, db, oldRows); got != before {
			t.Fatal("legacy records changed")
		}
	}
	const schema = `SELECT schema_hash FROM schema_migrations WHERE version='0002'`
	if str(t, testdb.New(t), schema) != str(t, db, schema) {
		t.Fatal("fresh and upgraded catalogs differ")
	}
	ok := str(t, db, `SELECT (
        (SELECT bool_and(actor_login='legacy_unknown' AND actor_id=u.id) FROM batches)
        AND (SELECT bool_and(requested_by=u.id) FROM runs)
        AND (SELECT bool_and(kind='run' AND task_key=run_id::text) FROM jobs)
        AND NOT enabled AND NOT EXISTS(SELECT FROM sessions)
        AND to_regclass('logins') IS NULL
    )::text FROM users u WHERE role='legacy_unknown'`)
	if ok != "true" {
		t.Fatal("unsafe legacy attribution or job/session conversion")
	}
}

// G03: unexpected DDL, unknown revisions or changed checksums cannot be recorded
// as successful. A clean replay of the retained source backup is still possible.
func TestRejectDrift(t *testing.T) {
	for _, sql := range []string{
		"UPDATE alembic_version SET version_num='9999'",
		"DROP INDEX one_auto_run",
		"ALTER TABLE files ALTER COLUMN sha1 DROP NOT NULL",
		"ALTER TABLE jobs DROP CONSTRAINT jobs_pkey",
		"ALTER TABLE runs ADD extra text",
	} {
		t.Run(sql, func(t *testing.T) {
			db := testdb.Empty(t)
			loadLegacy(t, db)
			exec(t, db, sql)
			if err := migrate.Up(t.Context(), db); err == nil {
				t.Fatal("accepted incompatible legacy database")
			}
			if str(t, db, "SELECT (to_regclass('schema_migrations') IS NULL AND (SELECT count(*) FROM logins)=1)::text") != "true" {
				t.Fatal("mutated incompatible schema")
			}
		})
	}
	db := testdb.New(t)
	exec(t, db, "UPDATE schema_migrations SET checksum='damaged' WHERE version='0001'")
	for _, f := range []func(context.Context, *pgxpool.Pool) error{migrate.Up, migrate.Check} {
		if f(t.Context(), db) == nil {
			t.Fatal("accepted corrupted migration journal")
		}
	}
}
