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
	tag, err := tx.Exec(ctx, `INSERT INTO jobs(kind,task_key,run_id,attempt)
        SELECT 'run', run_id::text, run_id, 0 FROM runs
        WHERE run_id=$1 AND status='queued'
        ON CONFLICT (kind,task_key) DO NOTHING`, runID)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("run is not new and queued")
	}
	return err
}
