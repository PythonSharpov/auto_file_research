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

type operationMonitor struct {
	claim    Claim
	lastBusy time.Time
}

// Lock job then operation, just like acquisition and completion. A dispatch
// or pulse committed while waiting must be visible to the timeout decision.
func (m *operationMonitor) tick(ctx context.Context, db *pgxpool.Pool) (bool, error) {
	c := m.claim
	again := false
	err := owned(ctx, db, c, func(tx pgx.Tx) error {
		var assigned, healthy, overdue bool
		err := tx.QueryRow(ctx, `SELECT dispatched_at IS NOT NULL,
 coalesce(last_contact,claimed_at)>clock_timestamp()-interval '16 seconds',
 claimed_at<clock_timestamp()-interval '10 minutes' FROM operations WHERE id=$1 AND ticket IS NOT NULL FOR UPDATE`, c.Task).Scan(&assigned, &healthy, &overdue)
		if err != nil {
			return err
		}
		// Workers can reserve more operations than there are runner slots.
		// A busy runner is not an outage. Only dispatched operations or live
		// external graph steps count; waiting claims cannot prop each other up.
		if !assigned && !overdue {
			var busy bool
			err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM jobs j WHERE j.worker_id IS NOT NULL AND j.lease_until>now()
 AND (j.external_step OR EXISTS (
   SELECT FROM operations o WHERE o.id=CASE WHEN j.kind IN ('build','validate','trial') THEN j.task_key::uuid END
   AND o.kind=j.kind
   AND o.ticket IS NOT NULL AND o.dispatched_at IS NOT NULL
   AND o.last_contact>clock_timestamp()-interval '16 seconds')))`).Scan(&busy)
			if err != nil {
				return err
			}
			if busy {
				m.lastBusy = time.Now()
			}
			healthy = healthy || time.Since(m.lastBusy) < 16*time.Second
		}
		if overdue || !healthy {
			if assigned && !overdue && c.Attempt < maxAttempts {
				if _, err := tx.Exec(ctx, "UPDATE operations SET ticket=NULL WHERE id=$1", c.Task); err != nil {
					return err
				}
				return retryLocked(ctx, tx, c, time.Second)
			}
			return closeOperation(ctx, tx, c, "runner_unavailable", nil, nil, true)
		}
		again = true
		return renewLocked(ctx, tx, c)
	})
	return again && err == nil, err
}

func supervise(ctx context.Context, db *pgxpool.Pool, c Claim) error {
	m := operationMonitor{claim: c}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		again, err := m.tick(ctx, db)
		if err != nil || !again {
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
