package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestDispatchContactCannotReviveBlockedLease(t *testing.T) {
	db := pending(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	fixtureRun(t, db, 1, 0)
	step := stepClaim(t, db)
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := CreateSearch(ctx, tx, "00000000-0000-0000-0000-000000000001", "rule demo { condition: false }")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := NextSearch(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	// Hold both rows without updating them. Each pulse begins on a live
	// lease, but the database clock passes both deadlines while it waits.
	sql(t, db, "UPDATE jobs SET lease_until=clock_timestamp()+interval '2 seconds'")
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if tag, err := tx.Exec(ctx, "SELECT job_id FROM jobs FOR UPDATE"); err != nil || tag.RowsAffected() != 2 {
		t.Fatal("expected one graph job and one archive scan", err)
	}
	done := make(chan error, 2)
	go func() {
		_, _, _, err := StepContact(ctx, db, step.JobID, step.Attempt, step.WorkerID)
		done <- err
	}()
	go func() {
		c := Claim{JobID: scan.Job, Attempt: scan.Attempt, WorkerID: scan.Token, Kind: "yara_search"}
		_, err := SearchContact(ctx, db, &c)
		done <- err
	}()
	eventually(t, func() bool {
		return check(t, db, "SELECT count(*)=2 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))", int32(tx.Conn().PgConn().PID()))
	})
	eventually(t, func() bool {
		return check(t, db, "SELECT max(lease_until)<clock_timestamp() FROM jobs")
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; !errors.Is(err, ErrLeaseLost) {
			t.Fatal("blocked pulse revived an expired lease", err)
		}
	}
	if stats(t, db).Expired != 2 {
		t.Fatal("lost expiry state")
	}
	next := stepClaim(t, db)
	reassigned, err := NextSearch(ctx, db)
	if err != nil || next.JobID != step.JobID || next.Attempt != step.Attempt+1 ||
		reassigned.Job != scan.Job || reassigned.Attempt != scan.Attempt+1 {
		t.Fatal("jobs could not be reclaimed", err)
	}
}
