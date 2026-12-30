package queue

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each context link points to a successful action or an evaluated condition.
// Merge and Return propagate the link belonging to this activation alone.
func (x *execution) input(ctx context.Context, tx pgx.Tx, a activation) (executor.Input, error) {
	n := x.scope(a.path).Nodes[a.node]
	dep := x.Library[n.ModuleID]
	in := executor.Input{Kind: dep.Purpose, Image: dep.Image, Source: dep.Source, Routes: dep.Routes, Params: n.Params, Previous: []executor.Previous{}}
	if n.Kind == "YaraCondition" {
		in.Kind = "yara"
		in.Policy = n.Policy
		for _, id := range n.RuleIDs {
			in.Rules = append(in.Rules, executor.Rule{ID: id, Source: x.Library[id].Source})
		}
	} else if n.ModuleID == "zip" || n.ModuleID == "zip_recursive" {
		in.Kind = n.ModuleID
	}
	var current, original executor.Metadata
	err := tx.QueryRow(ctx, `SELECT to_jsonb(a),a.depth,to_jsonb(o) FROM artifacts a JOIN artifacts o USING(run_id)
 WHERE a.artifact_id=$1 AND o.parent_artifact_id IS NULL`, a.artifact).Scan(&current, &in.Budget.Depth, &original)
	if err != nil {
		return in, err
	}
	in.Child = in.Budget.Depth > 0
	original.Lineage = []json.RawMessage{}
	current.Lineage = []json.RawMessage{}
	in.Metadata, in.Original = &current, &original
	if in.Child {
		rows, err := tx.Query(ctx, `WITH RECURSIVE tree AS (
   SELECT * FROM artifacts WHERE artifact_id=$1 AND run_id=$2 UNION ALL
   SELECT p.* FROM tree c JOIN artifacts p ON p.artifact_id=c.parent_artifact_id AND p.run_id=$2)
   SELECT to_jsonb(tree)-'header' FROM tree ORDER BY depth`, a.artifact, x.id)
		if err != nil {
			return in, err
		}
		current.Lineage, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			return in, err
		}
	}
	if a.head == "" {
		return in, nil
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE chain AS (
 SELECT context_head,context_entry,kind FROM steps WHERE activation_id=$1 AND run_id=$2 UNION ALL
 SELECT s.context_head,s.context_entry,s.kind FROM chain c JOIN steps s ON s.activation_id=c.context_head AND s.run_id=$2)
 SELECT context_entry,kind FROM chain`, a.head, x.id)
	if err != nil {
		return in, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw json.RawMessage
		var kind string
		if err = rows.Scan(&raw, &kind); err != nil {
			return in, err
		}
		if kind == "Action" {
			var prev executor.Previous
			if err = json.Unmarshal(raw, &prev); err != nil {
				return in, err
			}
			in.Previous = append(in.Previous, prev)
		} else {
			in.Conditions = append(in.Conditions, raw)
		}
	}
	slices.Reverse(in.Previous)
	slices.Reverse(in.Conditions)
	return in, rows.Err()
}

func NextStep(ctx context.Context, pool *pgxpool.Pool) (executor.Assignment, error) {
	// A full runner can leave a backlog older than the outage threshold.
	// Remember recent polls even when the last active slot just finished.
	if _, err := pool.Exec(ctx, `INSERT INTO heartbeats(service,detail) VALUES ('runner','{}')
 ON CONFLICT(service) DO UPDATE SET last_seen=clock_timestamp()
 WHERE heartbeats.last_seen<now()-interval '3 seconds'`); err != nil {
		return executor.Assignment{}, err
	}
	a, err := claimGraph(ctx, pool, true)
	if err == nil && a.Job == "" {
		err = pgx.ErrNoRows
	}
	return a, err
}

// The dispatch token is freshly generated for each attempt. A lost contact
// cannot resume a new lease even when a worker restarts with the same name.
func StepContact(ctx context.Context, pool *pgxpool.Pool, jobID string, attempt int, ticket string) (Claim, executor.Input, bool, error) {
	c := Claim{Kind: "step", JobID: jobID, WorkerID: ticket, Attempt: attempt}
	var in executor.Input
	var preview bool
	err := pool.QueryRow(ctx, lockDispatch+`
 UPDATE jobs j SET lease_until=least(x.deadline,clock_timestamp()+interval '30 seconds')
 FROM held h JOIN executions x ON x.id=h.execution_id
 WHERE j.job_id=h.job_id AND h.external_step AND h.lease_until>clock_timestamp() AND x.status='running'
 AND x.deadline>clock_timestamp() AND `+permitted+`
 RETURNING x.id::text,j.task_key,j.binding,x.preview`, jobID, attempt, ticket, c.Kind).Scan(&c.RunID, &c.Task, &in, &preview)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrLeaseLost
	}
	return c, in, preview, err
}

func temporary(code string) bool {
	switch code {
	case "runner_unavailable", "input_unavailable", "isolation_unavailable":
		return true
	}
	return false
}

func CompleteStep(ctx context.Context, pool *pgxpool.Pool, c Claim, out executor.Output) error {
	if c.Kind != "step" || out.Attempt != c.Attempt || out.Schema != executor.Schema {
		return ErrLeaseLost
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		x, err := lockExecution(ctx, tx, c.RunID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, lockDispatch+`
 SELECT 1 FROM held WHERE execution_id=$5 AND task_key=$6 AND external_step AND lease_until>clock_timestamp()`,
			c.JobID, c.Attempt, c.WorkerID, c.Kind, c.RunID, c.Task)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if temporary(out.Error) && c.Attempt < maxAttempts {
			tag, err = tx.Exec(ctx, `UPDATE jobs SET worker_id=NULL,binding=NULL,lease_until=clock_timestamp(),
   available_at=clock_timestamp()+make_interval(secs=>$2) WHERE job_id=$1 AND lease_until>clock_timestamp()`, c.JobID, c.Attempt)
			if err == nil && tag.RowsAffected() != 1 {
				return ErrLeaseLost
			}
			return err
		}
		a, err := loadActivation(ctx, tx, c)
		if err != nil {
			return err
		}
		return x.complete(ctx, tx, c, a, out)
	})
}
