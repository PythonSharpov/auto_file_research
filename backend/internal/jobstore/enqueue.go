// Package jobstore registers work without linking ingestion to worker code.
package jobstore

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
)

// Enqueue joins the caller's registration transaction. Once the run has
// finished, replaying this call cannot recreate its job.
func Enqueue(ctx context.Context, tx pgx.Tx, runID string) error {
	tag, err := tx.Exec(ctx, `WITH engine AS (
        INSERT INTO executions(id,preview,actor,sha256,version,snapshot)
        SELECT run_id,false,requested_by,sha256,version,snapshot FROM runs
        WHERE run_id=$1 AND version<>'initial-v1' AND status='queued'
        RETURNING id)
        INSERT INTO jobs(kind,task_key,run_id,attempt,execution_id)
        SELECT 'run', r.run_id::text, r.run_id, 0,e.id FROM runs r LEFT JOIN engine e ON e.id=r.run_id
        WHERE r.run_id=$1 AND r.status='queued'
        ON CONFLICT (kind,task_key) DO NOTHING`, runID)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("run is not new and queued")
	}
	return err
}
