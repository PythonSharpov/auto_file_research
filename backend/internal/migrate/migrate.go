// Package migrate upgrades an empty installation or a verified PR #1 database.
package migrate

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var files embed.FS

type migration struct {
	version, sql, checksum string
}

func load(version string) migration {
	b, err := files.ReadFile(version + ".sql")
	if err != nil {
		panic(err)
	}
	sql := strings.ReplaceAll(string(b), "\r\n", "\n")
	return migration{version, sql, digest(sql)}
}

func digest(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }

var steps = []migration{load("0001"), load("0002"), load("0003"), load("0004"), load("0005"), load("0006"), load("0007")}

// Signature of the frozen Alembic 0001 catalog, independently verified against
// 0001.sql on every clean install. It excludes schema names, OIDs and owners.
const legacySignature = "a276743dbab5910c0fc32b960c3553e4c78b60fdb77af032cce7148a3e46e215"

// Include column definitions, references, checks and valid indexes. Order by
// C collation so that restoring onto a host with another locale still works.
const signatureSQL = `
WITH tables AS (
    SELECT oid,relname FROM pg_class
    WHERE relnamespace=current_schema()::regnamespace
      AND relkind IN ('r','p') AND relname <> 'schema_migrations'
), entries AS (
    SELECT format('%I.%I:%s:%s:%s', t.relname, a.attname,
                  format_type(a.atttypid,a.atttypmod), a.attnotnull,
                  pg_get_expr(d.adbin,d.adrelid)) AS item
    FROM tables t JOIN pg_attribute a ON a.attrelid=t.oid
    LEFT JOIN pg_attrdef d ON d.adrelid=t.oid AND d.adnum=a.attnum
    WHERE a.attnum>0 AND NOT a.attisdropped
    UNION ALL
    SELECT format('%I:%I:%s', t.relname,c.conname,pg_get_constraintdef(c.oid))
    FROM tables t JOIN pg_constraint c ON c.conrelid=t.oid
    WHERE c.contype IN ('c','f','p','u')
    UNION ALL
    SELECT format('%I:%I:%s:%s:%s:%s',t.relname,k.relname,i.indisunique,
      i.indisvalid,pg_get_expr(i.indpred,i.indrelid),
      (SELECT string_agg(pg_get_indexdef(i.indexrelid,n,false),',' ORDER BY n)
       FROM generate_series(1,i.indnatts) n))
    FROM tables t JOIN pg_index i ON i.indrelid=t.oid
    JOIN pg_class k ON k.oid=i.indexrelid
)
SELECT coalesce(string_agg(item, E'\n' ORDER BY item COLLATE "C"),'') FROM entries`

func signature(ctx context.Context, tx pgx.Tx) (string, error) {
	var s string
	err := tx.QueryRow(ctx, signatureSQL).Scan(&s)
	return digest(s), err
}

const journalDDL = `
CREATE TABLE schema_migrations (
    version text PRIMARY KEY,
    checksum text NOT NULL,
    schema_hash text NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
DO $grants$
BEGIN
    IF current_schema()='public' THEN
        REVOKE ALL ON alembic_version, schema_migrations FROM PUBLIC, afr_app;
        GRANT SELECT ON alembic_version, schema_migrations TO afr_app;
    END IF;
END
$grants$;`

type reader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func history(ctx context.Context, db reader) (int, string, error) {
	rows, err := db.Query(ctx, "SELECT version,checksum,schema_hash FROM schema_migrations ORDER BY version")
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	var i int
	var version, checksum, shape string
	for rows.Next() {
		if err := rows.Scan(&version, &checksum, &shape); err != nil {
			return 0, "", err
		}
		if i >= len(steps) || steps[i].version != version || steps[i].checksum != checksum {
			return 0, "", fmt.Errorf("unknown or modified migration %q", version)
		}
		i++
	}
	return i, shape, rows.Err()
}

// Check is a cheap read-only readiness probe. Full catalog validation runs at setup.
func Check(ctx context.Context, pool *pgxpool.Pool) error {
	n, _, err := history(ctx, pool)
	if err != nil {
		return err
	}
	if n != len(steps) {
		return errors.New("incomplete schema migration")
	}
	return nil
}

// Up serializes each revision with an advisory transaction lock. Re-reading
// history under that lock allows concurrent installers to safely take turns.
func Up(ctx context.Context, pool *pgxpool.Pool) error {
	for {
		var done bool
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('afr:migrate'),hashtext(current_schema()))"); err != nil {
				return err
			}
			var count int
			var hasLegacy, hasJournal bool
			err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER(WHERE relname='alembic_version')>0,
                count(*) FILTER(WHERE relname='schema_migrations')>0
                FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind IN ('r','p')`).Scan(&count, &hasLegacy, &hasJournal)
			if err != nil {
				return err
			}
			if count != 0 {
				if !hasLegacy {
					return errors.New("database is not empty and has no Alembic baseline")
				}
				var valid bool
				if err = tx.QueryRow(ctx, "SELECT count(*)=1 AND min(version_num)='0001' FROM alembic_version").Scan(&valid); err != nil {
					return err
				}
				if !valid {
					return errors.New("unsupported Alembic version, expected 0001")
				}
			}
			n := 0
			expected := legacySignature
			if hasJournal {
				n, expected, err = history(ctx, tx)
				if err != nil {
					return err
				}
				if n == 0 {
					return errors.New("empty migration journal")
				}
			}
			if count != 0 {
				actual, err := signature(ctx, tx)
				if err != nil {
					return err
				}
				if actual != expected {
					return fmt.Errorf("schema mismatch before upgrade (catalog %s)", actual)
				}
			}
			if n == len(steps) {
				done = true
				return nil
			}
			step := steps[n]
			if n > 0 || count == 0 {
				if _, err = tx.Exec(ctx, step.sql); err != nil {
					return fmt.Errorf("migration %s: %w", step.version, err)
				}
			}
			shape, err := signature(ctx, tx)
			if err != nil {
				return err
			}
			if n == 0 {
				if shape != legacySignature {
					return fmt.Errorf("incorrect baseline schema: %s", shape)
				}
				if _, err = tx.Exec(ctx, journalDDL); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, "INSERT INTO schema_migrations(version,checksum,schema_hash) VALUES ($1,$2,$3)", step.version, step.checksum, shape)
			return err
		})
		if err != nil || done {
			return err
		}
	}
}
