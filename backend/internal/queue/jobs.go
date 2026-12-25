// Package queue owns the PostgreSQL work queue. Workers do not retain
// transactions while computing a result. Only the current lease may commit.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxAttempts = 3

var ErrLeaseLost = errors.New("job lease no longer owned")

type Claim struct {
	JobID, RunID, WorkerID string
	Task, Kind             string
	Attempt                int
	Version                string
	Snapshot               json.RawMessage
}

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

// Acquire returns (nil,nil) if no run is available. A crashed worker's last
// lease is allowed to expire before the next claimant records exhaustion.
func Acquire(ctx context.Context, pool *pgxpool.Pool, workerID string) (*Claim, error) {
	var claim *Claim
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		c := Claim{WorkerID: workerID}
		err := tx.QueryRow(ctx, `SELECT job_id::text,run_id::text,attempt FROM jobs
            WHERE kind='run' AND available_at<=now() AND lease_until<=now()
            ORDER BY available_at,job_id LIMIT 1 FOR UPDATE SKIP LOCKED`).
			Scan(&c.JobID, &c.RunID, &c.Attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if c.Attempt >= maxAttempts {
			if _, err = tx.Exec(ctx, `UPDATE runs SET status='failed',finished_at=clock_timestamp(),
                error_code='attempts_exhausted' WHERE run_id=$1 AND status IN ('queued','running')`, c.RunID); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "DELETE FROM jobs WHERE job_id=$1", c.JobID)
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE runs SET status='running',
              started_at=coalesce(started_at,clock_timestamp())
            WHERE run_id=$1 AND status IN ('queued','running')
            RETURNING version,snapshot`, c.RunID).Scan(&c.Version, &c.Snapshot)
		if errors.Is(err, pgx.ErrNoRows) {
			// An orphaned replay must not overwrite an already terminal run.
			_, err = tx.Exec(ctx, "DELETE FROM jobs WHERE job_id=$1", c.JobID)
			return err
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE jobs SET worker_id=$1,attempt=attempt+1,
            lease_until=clock_timestamp()+interval '30 seconds'
            WHERE job_id=$2 RETURNING attempt`, workerID, c.JobID).Scan(&c.Attempt)
		claim = &c
		return err
	})
	if err != nil {
		return nil, err
	}
	return claim, nil
}

// Check the deadline again in every write after acquiring this lock, since a
// competing transaction can hold the row past expiration.
func owned(ctx context.Context, pool *pgxpool.Pool, c Claim, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		task, kind := c.Task, c.Kind
		if kind == "" {
			task, kind = c.RunID, "run"
		}
		tag, err := tx.Exec(ctx, `SELECT 1 FROM jobs WHERE job_id=$1 AND task_key=$2
            AND kind=$5 AND worker_id=$3 AND attempt=$4 AND lease_until>clock_timestamp()
            FOR UPDATE`, c.JobID, task, c.WorkerID, c.Attempt, kind)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return fn(tx)
	})
}

func Renew(ctx context.Context, pool *pgxpool.Pool, c Claim) error {
	return owned(ctx, pool, c, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp()+interval '30 seconds'
            WHERE job_id=$1 AND lease_until>clock_timestamp()`, c.JobID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return err
	})
}

// Retry schedules a transient failure without resetting the attempt counter.
func Retry(ctx context.Context, pool *pgxpool.Pool, c Claim, delay time.Duration) error {
	if c.Attempt >= maxAttempts {
		if c.Task != "" {
			return CompleteOperation(ctx, pool, c, "attempts_exhausted", nil, nil)
		}
		return Finish(ctx, pool, c, nil, "attempts_exhausted")
	}
	return owned(ctx, pool, c, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE jobs SET worker_id=NULL,lease_until=clock_timestamp(),
            available_at=clock_timestamp()+$2::double precision*interval '1 second'
            WHERE job_id=$1 AND lease_until>clock_timestamp()`, c.JobID, delay.Seconds())
		if err == nil && tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return err
	})
}

type Step struct {
	NodeID string `json:"node_id"`
	Kind   string `json:"kind"`
}

// Finish atomically publishes the only visible result and removes the job.
func Finish(ctx context.Context, pool *pgxpool.Pool, c Claim, trace []Step, code string) error {
	if trace == nil {
		trace = []Step{}
	}
	status := "succeeded"
	if code != "" {
		status = "failed"
	}
	return owned(ctx, pool, c, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE runs SET status=$2,trace=$3,error_code=nullif($4,''),
            finished_at=clock_timestamp() WHERE run_id=$1 AND status='running'`, c.RunID, status, trace, code)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		tag, err = tx.Exec(ctx, `DELETE FROM jobs WHERE job_id=$1 AND lease_until>clock_timestamp()`, c.JobID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return err
	})
}
