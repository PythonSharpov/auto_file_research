package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func reserveTrial(t *testing.T, db *pgxpool.Pool, worker string) Claim {
	t.Helper()
	sql(t, db, `WITH op AS (
 INSERT INTO operations(kind,actor,required_role,request)
 SELECT 'trial',id,'analyst','{}' FROM users WHERE login='watcher' RETURNING id)
 INSERT INTO jobs(kind,task_key,attempt) SELECT 'trial',id::text,0 FROM op`)
	c, err := AcquireOperation(t.Context(), db, worker)
	if c == nil || err != nil {
		t.Fatal("trial claim", c, err)
	}
	return *c
}

func TestOperationBusyRunner(t *testing.T) {
	db := pending(t, 0)
	ctx := t.Context()
	active := reserveTrial(t, db, "active")
	waiting := reserveTrial(t, db, "waiting")
	sql(t, db, "UPDATE operations SET claimed_at=now()-interval '30 seconds'")
	sql(t, db, "UPDATE operations SET dispatched_at=now(),last_contact=now() WHERE id=$1", active.Task)
	m := operationMonitor{claim: waiting}
	if again, err := m.tick(ctx, db); !again || err != nil {
		t.Fatal("failed a waiting operation while the runner was busy", err)
	}
	if err := CompleteOperation(ctx, db, active, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if again, err := m.tick(ctx, db); !again || err != nil {
		t.Fatal("must allow the freed slot to poll again", err)
	}
	// Another waiting job cannot keep this claim alive. No runner took it.
	reserveTrial(t, db, "also-waiting")
	m.lastBusy = time.Now().Add(-time.Minute)
	if again, err := m.tick(ctx, db); again || err != nil {
		t.Fatal("missing runner not detected", err)
	}
	if !check(t, db, `SELECT status='failed' AND error_code='runner_unavailable' AND ticket IS NULL
 FROM operations WHERE id=$1`, waiting.Task) {
		t.Fatal("unassigned operation did not terminate")
	}
}

func TestOperationPulseDuringTimeoutCheck(t *testing.T) {
	db := pending(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	c := reserveTrial(t, db, "one")
	sql(t, db, `UPDATE operations SET dispatched_at=now()-interval '1 minute',
 last_contact=now()-interval '30 seconds'`)
	// Block only the job row. The dispatcher's pulse can still commit.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int32
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM jobs WHERE job_id=$1 FOR UPDATE", c.JobID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	m := operationMonitor{claim: c}
	done := make(chan error, 1)
	go func() {
		again, err := m.tick(ctx, db)
		if !again && err == nil {
			err = errors.New("monitor released a live assignment")
		}
		done <- err
	}()
	eventually(t, func() bool {
		return check(t, db, "SELECT EXISTS(SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", pid)
	})
	sql(t, db, "UPDATE operations SET last_contact=clock_timestamp() WHERE id=$1", c.Task)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT worker_id=$1 AND attempt=1 AND lease_until>now() FROM jobs", c.WorkerID) {
		t.Fatal("fresh pulse was ignored")
	}

	// Once actually stale, retire the ticket before releasing the retry.
	sql(t, db, "UPDATE operations SET last_contact=now()-interval '30 seconds'")
	if again, err := m.tick(ctx, db); again || err != nil {
		t.Fatal("stale dispatch must retry", err)
	}
	if !check(t, db, "SELECT ticket IS NULL AND status='running' FROM operations") ||
		!check(t, db, "SELECT worker_id IS NULL AND attempt=1 FROM jobs") {
		t.Fatal("stale ticket retained on retry")
	}
	if err := CompleteOperation(ctx, db, c, "", nil, nil); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("late completion", err)
	}
}
