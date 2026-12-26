package queue

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/PythonSharpov/auto_file_research/backend/internal/jobstore"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Build jobs through the same transaction boundary as HTTP registration.
func pending(t *testing.T, n int) *pgxpool.Pool {
	t.Helper()
	db := testdb.New(t)
	ctx := t.Context()
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO files VALUES (repeat('a',64),repeat('b',40),
             repeat('c',32),3,'abc','UTF-8','text/plain','{}','ok',NULL,now())`)
		if err != nil {
			return err
		}
		for range n {
			var id string
			err = tx.QueryRow(ctx, `INSERT INTO runs
                (run_id,sha256,reason,status,version,snapshot,trace,requested_by)
                SELECT gen_random_uuid(),repeat('a',64),'manual','queued','initial-v1',
                    '{"entry_id":"end","nodes":{"end":{"kind":"End"}}}'::jsonb,'[]'::jsonb,id
                FROM users WHERE login='watcher' RETURNING run_id::text`).Scan(&id)
			if err != nil {
				return err
			}
			if err = jobstore.Enqueue(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func sql(t *testing.T, db *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, db *pgxpool.Pool, query string, args ...any) bool {
	t.Helper()
	var ok bool
	if err := db.QueryRow(t.Context(), query, args...).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func next(t *testing.T, db *pgxpool.Pool) Claim {
	t.Helper()
	c, err := Acquire(t.Context(), db, "one")
	if err != nil || c == nil {
		t.Fatalf("expected a claim, got %v / %v", c, err)
	}
	return *c
}

func empty(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	c, err := Acquire(t.Context(), db, "two")
	if err != nil || c != nil {
		t.Fatalf("unexpected claim %v / %v", c, err)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	end := time.Now().Add(8 * time.Second)
	for !ok() {
		if time.Now().After(end) {
			t.Fatal("condition timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func stats(t *testing.T, db *pgxpool.Pool) Stats {
	t.Helper()
	s, err := Status(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// G13: use a barrier, not timing comparisons. Every active slot stays blocked
// while the test counts leases and independent replica heartbeats in PostgreSQL.
func TestParallelReplicas(t *testing.T) {
	db := pending(t, 8)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	release := make(chan struct{})
	var calls atomic.Int32
	execute := func(ctx context.Context, c Claim) ([]Step, string, error) {
		calls.Add(1)
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-release:
			return executeEnd(ctx, c)
		}
	}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- run(ctx, db, 2, time.Second, execute) }()
	}
	eventually(t, func() bool { return calls.Load() == 4 && stats(t, db).Workers == 2 })
	s := stats(t, db)
	if s.Active != 4 || s.Depth != 8 || s.Expired != 0 || s.LastSeen == nil {
		t.Fatalf("parallelism: %+v", s)
	}
	close(release)
	eventually(t, func() bool { return stats(t, db).Depth == 0 })
	stop()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 8 || stats(t, db).Workers != 0 {
		t.Fatal("duplicate job execution or worker did not stop")
	}
	if !check(t, db, `SELECT count(*)=8 AND bool_and(status='succeeded' AND error_code IS NULL
        AND trace='[{"node_id":"end","kind":"End"}]'::jsonb
        AND created_at<=started_at AND started_at<=finished_at) FROM runs`) {
		t.Fatal("invalid traces")
	}
}

func TestSkipLockedAndRetry(t *testing.T) {
	db := pending(t, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id string
	if err = tx.QueryRow(ctx, "SELECT job_id::text FROM jobs ORDER BY available_at,jobs.job_id LIMIT 1 FOR UPDATE").Scan(&id); err != nil {
		t.Fatal(err)
	}
	other, err := Acquire(ctx, db, "second")
	if err != nil || other == nil || other.JobID == id {
		t.Fatal("did not skip locked job", err)
	}
	if err = Retry(ctx, db, *other, time.Hour); err != nil {
		t.Fatal(err)
	}
	empty(t, db)
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if next(t, db).JobID != id {
		t.Fatal("wrong unlocked job")
	}
	sql(t, db, "UPDATE jobs SET available_at=now() WHERE job_id=$1", other.JobID)
	if next(t, db).Attempt != 2 {
		t.Fatal("retry reset attempt")
	}
}

// G14: ownership includes the replica, attempt, job, run and database deadline.
func TestLeaseFencing(t *testing.T) {
	db := pending(t, 1)
	ctx := t.Context()
	first := next(t, db)
	empty(t, db)
	wrong := first
	wrong.WorkerID = "another"
	if err := Renew(ctx, db, wrong); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("wrong owner", err)
	}
	sql(t, db, "UPDATE jobs SET lease_until=now()+interval '5 seconds'")
	if err := Renew(ctx, db, first); err != nil {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT lease_until>now()+interval '10 seconds' FROM jobs") {
		t.Fatal("lease not extended")
	}
	sql(t, db, "UPDATE jobs SET lease_until=now()-interval '1 second'")
	if stats(t, db).Expired != 1 {
		t.Fatal("expired lease not visible")
	}
	if err := Renew(ctx, db, first); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if err := Finish(ctx, db, first, nil, "stale"); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	second := next(t, db)
	if second.Attempt != 2 || second.RunID != first.RunID {
		t.Fatal("not reissued")
	}
	if err := Retry(ctx, db, first, 0); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if err := Finish(ctx, db, first, nil, "stale"); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if err := process(ctx, db, second, executeEnd, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := Finish(ctx, db, second, nil, "duplicate"); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT status='succeeded' AND error_code IS NULL AND jsonb_array_length(trace)=1 FROM runs") {
		t.Fatal("late write")
	}
}

// Keep a real callback running past a short database lease. Wait for the
// database clock, not a local sleep, before a competing worker tries to claim.
func TestRunningJobRenewsAndCancelsOnLeaseLoss(t *testing.T) {
	db := pending(t, 1)
	c := next(t, db)
	var initial time.Time
	if err := db.QueryRow(t.Context(), "UPDATE jobs SET lease_until=now()+interval '1 second' RETURNING lease_until").Scan(&initial); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	execute := func(ctx context.Context, c Claim) ([]Step, string, error) {
		<-ctx.Done()
		return executeEnd(ctx, c) // A callback that still returns a late success.
	}
	go func() { result <- process(ctx, db, c, execute, 20*time.Millisecond) }()
	eventually(t, func() bool {
		return check(t, db, "SELECT now()>$1::timestamptz AND lease_until>now()+interval '10 seconds' FROM jobs", initial)
	})
	empty(t, db)
	sql(t, db, "UPDATE jobs SET worker_id='replacement'")
	if err := <-result; !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT status='running' AND trace='[]'::jsonb FROM runs") {
		t.Fatal("late success accepted")
	}
}

// G15: a lost worker is eventually fenced and cannot block a later job.
func TestCrashLimitAndInvalidSnapshot(t *testing.T) {
	db := pending(t, 3)
	ctx := t.Context()
	for i := 1; i <= maxAttempts; i++ {
		c := next(t, db)
		if c.Attempt != i {
			t.Fatalf("expected attempt %d", i)
		}
		sql(t, db, "UPDATE jobs SET lease_until=now()-interval '1 second' WHERE job_id=$1", c.JobID)
	}
	empty(t, db) // This claim marks the expired third attempt as terminal.
	c := next(t, db)
	c.Snapshot = json.RawMessage(`{"entry_id":"unsafe","nodes":{"unsafe":{"kind":"Action"}}}`)
	if err := process(ctx, db, c, executeEnd, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := process(ctx, db, next(t, db), executeEnd, time.Second); err != nil {
		t.Fatal(err)
	}
	if !check(t, db, `SELECT count(*) FILTER(WHERE error_code='attempts_exhausted' AND status='failed')=1
           AND count(*) FILTER(WHERE error_code='invalid_snapshot' AND status='failed')=1
           AND count(*) FILTER(WHERE status='succeeded')=1
           AND bool_and(finished_at IS NOT NULL) FROM runs`) {
		t.Fatal("incorrect terminal states")
	}
	if stats(t, db).Depth != 0 {
		t.Fatal("unfinished jobs")
	}
}

func TestStopCancelsActiveAndLeavesLease(t *testing.T) {
	db := pending(t, 2)
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	started := make(chan struct{})
	execute := func(ctx context.Context, c Claim) ([]Step, string, error) {
		close(started)
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- run(ctx, db, 1, 20*time.Millisecond, execute) }()
	select {
	case <-started:
		stop()
	case <-ctx.Done():
		t.Fatal("worker never started")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT count(*)=2 AND sum(attempt)=1 FROM jobs") {
		t.Fatal("shutdown claimed another job or removed its lease")
	}
}
