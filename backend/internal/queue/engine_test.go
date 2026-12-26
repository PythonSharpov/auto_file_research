package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/PythonSharpov/auto_file_research/backend/internal/jobstore"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each start has one isolated call followed by a terminal. The test drives
// the commit boundary directly so failure timing does not depend on sleeps.
func fixtureRun(t *testing.T, db *pgxpool.Pool, starts int, limit int) string {
	t.Helper()
	id := uuid.NewString()
	s := graph.Snapshot{Root: graph.Document{GraphID: uuid.NewString(), SchemaVersion: graph.Schema}, Limits: graph.DefaultLimits()}
	if limit > 0 {
		s.Limits.Activations = limit
	}
	d := &s.Root
	d.Nodes = []graph.Node{{ID: "ok", Kind: "End", Outcome: "success"}, {ID: "bad", Kind: "End", Outcome: "failure"}}
	for i := range starts {
		start, action := fmt.Sprint("start", i), fmt.Sprint("action", i)
		end := "ok"
		if i == 1 {
			end = "bad"
		}
		d.Starts = append(d.Starts, graph.Start{ID: start, Active: true})
		d.Nodes = append(d.Nodes, graph.Node{ID: start, Kind: "Start"}, graph.Node{ID: action, Kind: "Action", ModuleID: "zip"})
		d.Edges = append(d.Edges, graph.Edge{ID: start, FromID: start, Port: "Next", ToID: action},
			graph.Edge{ID: action, FromID: action, Port: "Next", ToID: end}, graph.Edge{ID: "err" + action, FromID: action, Port: "Error", ToID: "ok"})
	}
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO runs (run_id,sha256,reason,status,version,snapshot,trace,requested_by)
 SELECT $1,repeat('a',64),'manual','queued',$2,$3,'[]',id FROM users WHERE login='watcher'`, id, uuid.NewString(), s)
	if err != nil {
		t.Fatal(err)
	}
	if err = jobstore.Enqueue(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range starts + 1 {
		if _, err = claimGraph(ctx, db, false); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func stepClaim(t *testing.T, db *pgxpool.Pool) Claim {
	t.Helper()
	a, err := NextStep(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	c, _, _, err := StepContact(t.Context(), db, a.Job, a.Attempt, a.Token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func answer(c Claim, n int) executor.Output {
	b := executor.VerifiedBatch{Schema: "ArtifactBatch/v1", Mode: "keep", Result: executor.Value{Kind: "json", Value: json.RawMessage("42")}, Items: []executor.VerifiedItem{}}
	for i := range n {
		b.Mode = "replace"
		b.Items = append(b.Items, executor.VerifiedItem{Ordinal: i, Slot: fmt.Sprint("part", i), Depth: 1, Label: "copy", Emit: true,
			Metadata: executor.Metadata{SHA256: "duplicated", Size: 3, Header: json.RawMessage("{}")}})
	}
	raw, _ := json.Marshal(b)
	return executor.Output{Schema: executor.Schema, Attempt: c.Attempt, Payload: raw}
}

func TestGraphReplayAndCounters(t *testing.T) {
	db := pending(t, 0)
	ctx := t.Context()
	for _, limit := range []int{0, 3} {
		id := fixtureRun(t, db, 1, limit)
		first := stepClaim(t, db)
		sql(t, db, "UPDATE jobs SET lease_until=now() WHERE job_id=$1", first.JobID)
		second := stepClaim(t, db)
		if second.Task != first.Task || second.Attempt != 2 {
			t.Fatal(second)
		}
		if err := CompleteStep(ctx, db, first, answer(first, 2)); !errors.Is(err, ErrLeaseLost) {
			t.Fatal(err)
		}
		if err := CompleteStep(ctx, db, second, answer(second, 2)); err != nil {
			t.Fatal(err)
		}
		if err := CompleteStep(ctx, db, second, answer(second, 2)); !errors.Is(err, ErrLeaseLost) {
			t.Fatal(err)
		}
		if !check(t, db, `SELECT children=2 AND bytes=6 AND
   (SELECT count(*) FROM artifacts WHERE run_id=$1 AND depth>0)=2 AND
   (SELECT count(*) FROM action_results WHERE run_id=$1)=1 FROM executions WHERE id=$1`, id) {
			t.Fatal("counter mismatch or duplicate")
		}
		if limit > 0 {
			if !check(t, db, "SELECT pending=0 AND error_code='activation_limit' AND status='failed' FROM executions WHERE id=$1", id) {
				t.Fatal("cap not enforced")
			}
		} else {
			if !check(t, db, "SELECT count(*)=2 FROM jobs WHERE execution_id=$1", id) {
				t.Fatal("lost or extra emissions")
			}
			for range 2 {
				if _, err := claimGraph(ctx, db, false); err != nil {
					t.Fatal(err)
				}
			}
			if !check(t, db, "SELECT status='succeeded' AND pending=0 FROM executions WHERE id=$1", id) {
				t.Fatal("not done")
			}
		}
	}
}

func TestConcurrentBranchesAndExpiry(t *testing.T) {
	db := pending(t, 0)
	ctx := t.Context()
	id := fixtureRun(t, db, 2, 0)
	calls := []Claim{stepClaim(t, db), stepClaim(t, db)}
	var wg sync.WaitGroup
	for _, c := range calls {
		wg.Go(func() {
			if err := CompleteStep(ctx, db, c, answer(c, 0)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	for range 2 {
		wg.Go(func() {
			for range 200 {
				_, err := claimGraph(ctx, db, false)
				if errors.Is(err, pgx.ErrNoRows) {
					time.Sleep(time.Millisecond)
					continue
				}
				if err != nil {
					t.Error(err)
				}
				return
			}
			t.Error("no terminal job")
		})
	}
	wg.Wait()
	if !check(t, db, `SELECT pending=0 AND created=6 AND status='failed' AND error_code='end_failure'
  AND (SELECT count(*) FROM archive_actions WHERE run_id=$1)=2 FROM executions WHERE id=$1`, id) {
		t.Fatal("branch outcome lost")
	}
	id = fixtureRun(t, db, 2, 0)
	late := stepClaim(t, db)
	sql(t, db, "UPDATE executions SET deadline=now() WHERE id=$1", id)
	if err := expire(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := CompleteStep(ctx, db, late, answer(late, 0)); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if !check(t, db, `SELECT status='failed' AND error_code='deadline' AND pending=0 AND NOT EXISTS(SELECT FROM jobs)
  FROM executions WHERE id=$1`, id) {
		t.Fatal("deadline did not fence jobs")
	}
}

func TestRunnerBacklogAndOutage(t *testing.T) {
	db := pending(t, 0)
	ctx := t.Context()
	id := fixtureRun(t, db, 1, 0)
	c := stepClaim(t, db)
	if err := CompleteStep(ctx, db, c, executor.Output{Attempt: c.Attempt, Schema: executor.Schema, Error: "runner_unavailable"}); err != nil {
		t.Fatal(err)
	}
	sql(t, db, "UPDATE jobs SET available_at=now()-interval '30 seconds'")
	if _, err := claimGraph(ctx, db, false); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("healthy backlog should not waste retries", err)
	}
	sql(t, db, "UPDATE heartbeats SET last_seen=now()-interval '1 minute' WHERE service='runner'")
	for range 2 {
		sql(t, db, "UPDATE jobs SET available_at=now()-interval '30 seconds'")
		if _, err := claimGraph(ctx, db, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := claimGraph(ctx, db, false); err != nil {
		t.Fatal(err)
	}
	if !check(t, db, "SELECT status='succeeded' AND warnings=1 AND pending=0 FROM executions WHERE id=$1", id) {
		t.Fatal("missing Error route")
	}
}
