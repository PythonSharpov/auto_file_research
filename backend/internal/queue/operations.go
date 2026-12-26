package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EnqueueOperation joins the caller's transaction. No run or upload is created.
func EnqueueOperation(ctx context.Context, tx pgx.Tx, id string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO jobs(kind,task_key,attempt)
 SELECT kind,id::text,0 FROM operations WHERE id=$1 AND status='queued'
 ON CONFLICT DO NOTHING`, id)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}

// AcquireOperation reserves a worker slot, not a second job in the run pool.
func AcquireOperation(ctx context.Context, db *pgxpool.Pool, worker string) (*Claim, error) {
	var result *Claim
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		c := Claim{WorkerID: worker}
		err := tx.QueryRow(ctx, `SELECT job_id::text,task_key,kind,attempt FROM jobs
 WHERE kind IN ('build','validate','trial') AND available_at<=now() AND lease_until<=now()
 ORDER BY available_at,job_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&c.JobID, &c.Task, &c.Kind, &c.Attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var status string
		err = tx.QueryRow(ctx, `SELECT status FROM operations WHERE id=$1 AND kind=$2 FOR UPDATE`, c.Task, c.Kind).Scan(&status)
		if err != nil {
			return err
		}
		if status != "queued" && status != "running" && status != "building" {
			_, err = tx.Exec(ctx, "DELETE FROM jobs WHERE job_id=$1", c.JobID)
			return err
		}
		if c.Attempt >= maxAttempts {
			return closeOperation(ctx, tx, c, "attempts_exhausted", nil, nil, false)
		}
		_, err = tx.Exec(ctx, `UPDATE operations SET ticket=gen_random_uuid(),claimed_at=clock_timestamp(),
 dispatched_at=NULL,last_contact=NULL,status=CASE WHEN kind='build' THEN 'building' ELSE 'running' END WHERE id=$1`, c.Task)
		if err != nil {
			return err
		}
		if c.Kind != "trial" {
			_, err = tx.Exec(ctx, `UPDATE revision_state SET status=CASE WHEN $2='build' THEN 'building' ELSE 'checking' END
 WHERE revision=(SELECT revision FROM operations WHERE id=$1)`, c.Task, c.Kind)
			if err != nil {
				return err
			}
		}
		err = tx.QueryRow(ctx, `UPDATE jobs SET worker_id=$1,attempt=attempt+1,lease_until=clock_timestamp()+interval '30 seconds'
 WHERE job_id=$2 RETURNING attempt`, worker, c.JobID).Scan(&c.Attempt)
		result = &c
		return err
	})
	return result, err
}

func closeOperation(ctx context.Context, tx pgx.Tx, c Claim, code string, result, manifest json.RawMessage, live bool) error {
	status := "succeeded"
	if code != "" {
		status = "failed"
	}
	if code == "cancelled" {
		status = "cancelled"
	}
	var revision *string
	err := tx.QueryRow(ctx, `UPDATE operations SET status=$2,result=$3,error_code=$4,ticket=NULL
 WHERE id=$1 AND status IN ('queued','running','building') RETURNING revision::text`, c.Task, status, result, code).Scan(&revision)
	if err != nil {
		return err
	}
	if c.Kind != "trial" {
		if c.Kind != "build" {
			manifest = nil
		}
		_, err = tx.Exec(ctx, `UPDATE revision_state SET status=CASE WHEN $2='' THEN 'ready' ELSE 'failed' END,
 error_code=$2,manifest=$3 WHERE revision=$1 AND published_at IS NULL`, revision, code, manifest)
		if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM jobs WHERE job_id=$1 AND (NOT $2::bool OR lease_until>clock_timestamp())`, c.JobID, live)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}

func CompleteOperation(ctx context.Context, db *pgxpool.Pool, c Claim, code string, result, manifest json.RawMessage) error {
	return owned(ctx, db, c, func(tx pgx.Tx) error { return closeOperation(ctx, tx, c, code, result, manifest, true) })
}

// A live worker renews only while the runner is still reporting progress.
// A missing runner fails explicitly. Losing contact after delivery retries.
func supervise(ctx context.Context, db *pgxpool.Pool, c Claim) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		var assigned, healthy, overdue bool
		err := db.QueryRow(ctx, `SELECT dispatched_at IS NOT NULL,
 coalesce(last_contact,claimed_at)>clock_timestamp()-interval '16 seconds',
 claimed_at<clock_timestamp()-interval '10 minutes' FROM operations WHERE id=$1 AND ticket IS NOT NULL`, c.Task).Scan(&assigned, &healthy, &overdue)
		if err != nil {
			return err
		}
		if overdue || !healthy {
			if assigned && !overdue && c.Attempt < maxAttempts {
				return Retry(ctx, db, c, time.Second)
			}
			return CompleteOperation(ctx, db, c, "runner_unavailable", nil, nil)
		}
		if err = Renew(ctx, db, c); err != nil {
			return err
		}
	}
}
func ServeOperations(ctx context.Context, db *pgxpool.Pool, width int) {
	for range width {
		go func() {
			worker := uuid.NewString()
			for ctx.Err() == nil {
				c, err := AcquireOperation(ctx, db, worker)
				if err == nil && c != nil {
					_ = supervise(ctx, db, *c)
					continue
				}
				time.Sleep(400 * time.Millisecond)
			}
		}()
	}
	go func() {
		for ctx.Err() == nil {
			_, _ = db.Exec(ctx, `UPDATE operations SET request=NULL,result=NULL,status='expired'
 WHERE expires_at<now() AND request IS NOT NULL AND status IN ('succeeded','failed','cancelled')`)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	}()
}
