package search

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each committed page is a checkpoint. Rows arriving after the worklist
// snapshot are indexed by their writer, irrespective of source key order.
func Reindex(ctx context.Context, pool *pgxpool.Pool, force bool) error {
	for {
		done, err := Page(ctx, pool, force, 100)
		if done || err != nil {
			return err
		}
		force = false
	}
}

func Page(ctx context.Context, pool *pgxpool.Pool, force bool, limit int) (bool, error) {
	done := false
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var building bool
		var version int
		if err := tx.QueryRow(ctx, "SELECT building,normalization FROM search_state FOR UPDATE").Scan(&building, &version); err != nil {
			return err
		}
		if !building && version == Version && !force {
			done = true
			return nil
		}
		if !building || version != Version {
			if _, err := tx.Exec(ctx, `INSERT INTO search_pending SELECT source_id FROM search_origins ON CONFLICT DO NOTHING`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE search_state SET building=true,normalization=$1", Version); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, "SELECT source_id FROM search_pending ORDER BY source_id LIMIT $1", limit)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, key := range keys {
			p := strings.Split(key, "/")
			switch p[0] {
			case "files":
				err = IndexFile(ctx, tx, p[1])
			case "uploads":
				pos, e := strconv.Atoi(p[2])
				if e != nil {
					return e
				}
				err = IndexUpload(ctx, tx, p[1], pos)
			case "nodes":
				err = IndexStep(ctx, tx, p[1], "")
			case "scans":
				err = IndexScan(ctx, tx, p[1], p[2])
			default:
				return errors.New("unknown search source")
			}
			if err != nil {
				return err
			}
		}
		if len(keys) > 0 {
			_, err = tx.Exec(ctx, "DELETE FROM search_pending WHERE source_id=ANY($1)", keys)
			return err
		}
		// One snapshot for the source set and its projection, even while the
		// worker is completing steps or the watcher is registering duplicates.
		var bad string
		err = tx.QueryRow(ctx, `WITH counts AS (SELECT source_id,count(*) n FROM search_fields GROUP BY source_id)
   SELECT coalesce(o.kind,d.kind) FROM search_origins o FULL JOIN search_documents d USING(source_id)
   LEFT JOIN counts c USING(source_id)
   WHERE o.kind IS DISTINCT FROM d.kind OR d.normalization<>$1 OR d.field_count<>coalesce(c.n,0) LIMIT 1`, Version).Scan(&bad)
		if err == nil {
			return fmt.Errorf("incomplete search projection: %s", bad)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE search_state SET building=false")
		done = true
		return err
	})
	return done, err
}
