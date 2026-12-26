package queue

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// One immutable index per document, shared across calls. Bound the number
// retained by a process, not the number of paths through a graph.
type program struct {
	graph.Snapshot
	index map[string]graph.Index
}

var programs struct {
	sync.Mutex
	entries [8]*program
	keys    [8]string
	next    int
}

func loadProgram(ctx context.Context, tx pgx.Tx, id string) (*program, error) {
	programs.Lock()
	for i, k := range programs.keys {
		if k == id {
			p := programs.entries[i]
			programs.Unlock()
			return p, nil
		}
	}
	programs.Unlock()
	p := &program{}
	if err := tx.QueryRow(ctx, "SELECT snapshot FROM executions WHERE id=$1", id).Scan(&p.Snapshot); err != nil {
		return nil, err
	}
	p.index = map[string]graph.Index{"": graph.Build(p.Root)}
	for key, d := range p.Groups {
		p.index[key] = graph.Build(d)
	}
	programs.Lock()
	i := programs.next
	programs.entries[i], programs.keys[i] = p, id
	programs.next = (i + 1) % len(programs.keys)
	programs.Unlock()
	return p, nil
}
func (p *program) scope(path []string) graph.Index {
	index := p.index[""]
	for _, id := range path {
		group := index.Nodes[id].GroupID
		if group == "" {
			return graph.Index{}
		}
		index = p.index[group]
	}
	return index
}

type execution struct {
	id, code                           string
	preview                            bool
	pending, count, children, warnings int
	bytes                              int64
	*program
}

const permitted = `(NOT x.preview OR EXISTS(SELECT 1 FROM users u WHERE u.id=x.actor AND u.enabled AND u.role IN ('editor','admin')))`

// All writers acquire the execution first, then its job. Parallel runners
// never hold the execution lock while computing or transferring bytes.
func lockExecution(ctx context.Context, tx pgx.Tx, id string) (*execution, error) {
	x := &execution{id: id}
	err := tx.QueryRow(ctx, `SELECT preview,pending,created,children,bytes,warnings,error_code
 FROM executions x WHERE id=$1 AND status IN ('queued','running')
 AND (deadline IS NULL OR deadline>clock_timestamp()) AND `+permitted+` FOR UPDATE`, id).
		Scan(&x.preview, &x.pending, &x.count, &x.children, &x.bytes, &x.warnings, &x.code)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLeaseLost
	}
	if err != nil {
		return nil, err
	}
	x.program, err = loadProgram(ctx, tx, id)
	return x, err
}

func abortRun(ctx context.Context, tx pgx.Tx, id, code string) error {
	_, err := tx.Exec(ctx, `WITH revoked AS (DELETE FROM jobs WHERE execution_id=$1),
 closed AS (UPDATE steps SET status='cancelled',error_code=$2,finished_at=clock_timestamp()
 WHERE run_id=$1 AND status IN ('queued','running')),
 ended AS (UPDATE executions SET status='failed',finished_at=clock_timestamp(),error_code=$2,pending=0,
 children=(SELECT count(*) FROM artifacts WHERE run_id=$1 AND depth>0),
 bytes=(SELECT coalesce(sum(size),0) FROM artifacts WHERE run_id=$1 AND depth>0),
 warnings=(SELECT count(*) FROM steps WHERE run_id=$1 AND port='Error' AND status='failed')
 WHERE id=$1 AND status IN ('queued','running') RETURNING id)
 UPDATE runs SET status='failed',finished_at=clock_timestamp(),error_code=$2 WHERE run_id IN (SELECT id FROM ended)`, id, code)
	return err
}
func expire(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text,CASE WHEN deadline<=clock_timestamp() THEN 'deadline' ELSE 'permission_revoked' END
  FROM executions x WHERE status IN ('running','queued') AND
  (deadline<=clock_timestamp() OR NOT `+permitted+`) ORDER BY id LIMIT 32 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		victims, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Code string }])
		if err != nil {
			return err
		}
		for _, v := range victims {
			if err = abortRun(ctx, tx, v.ID, v.Code); err != nil {
				return err
			}
		}
		return nil
	})
}

type activation struct {
	id, node, start, artifact, head string
	path                            []string
	seq, used                       int
}
type target struct {
	node, edge, artifact string
	path                 []string
	ordinal              int
}

func (x *execution) schedule(ctx context.Context, tx pgx.Tx, a activation, next []target) error {
	if x.count+len(next) > x.Limits.Activations {
		return abortRun(ctx, tx, x.id, "activation_limit")
	}
	if a.used > x.Limits.ContextBytes {
		return abortRun(ctx, tx, x.id, "context_limit")
	}
	batch := &pgx.Batch{}
	for _, n := range next {
		if len(n.path) > x.Limits.GroupDepth {
			return abortRun(ctx, tx, x.id, "group_depth")
		}
		node := x.scope(n.path).Nodes[n.node]
		if node.ID == "" {
			return abortRun(ctx, tx, x.id, "invalid_target")
		}
		external := node.Kind == "YaraCondition" || node.Kind == "Action" || node.Kind == "PythonCondition"
		start := a.start
		if a.id == "" {
			start = n.node
		}
		dep := x.Library[node.ModuleID]
		if node.ModuleID == "zip" || node.ModuleID == "zip_recursive" {
			dep.Name = node.ModuleID
			dep.Version = 1
		}
		x.count++
		batch.Queue(`WITH s AS (
  INSERT INTO steps(run_id,seq,start_id,parent_activation_id,node_id,kind,instance_path,artifact_id,in_edge_id,ordinal,
  module_id,module_name,module_version,context_head,context_bytes)
  VALUES($1,$2,$3,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13::int,0),NULLIF($14,'')::uuid,$15)
  RETURNING activation_id,run_id)
  INSERT INTO jobs(kind,task_key,execution_id,attempt,external_step)
  SELECT 'step',activation_id::text,run_id,0,$16 FROM s`,
			x.id, x.count, start, a.id, n.node, node.Kind, n.path, n.artifact, n.edge, n.ordinal,
			node.ModuleID, dep.Name, dep.Version, a.head, a.used, external)
	}
	if batch.Len() > 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	x.pending += len(next)
	if a.id != "" {
		x.pending--
	}
	state := "running"
	if x.pending == 0 {
		state = "succeeded"
		if x.code != "" {
			state = "failed"
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE executions SET status=$2,pending=$3,created=$4,children=$5,bytes=$6,warnings=$7,error_code=$8,
 finished_at=CASE WHEN $3::int=0 THEN clock_timestamp() END
 WHERE id=$1 AND deadline>clock_timestamp() AND status='running'`, x.id, state, x.pending, x.count, x.children, x.bytes, x.warnings, x.code)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	if !x.preview && (x.pending == 0 || a.id == "") {
		_, err = tx.Exec(ctx, `UPDATE runs r SET status=x.status,started_at=x.started_at,finished_at=x.finished_at,
   error_code=NULLIF(x.error_code,'') FROM executions x WHERE r.run_id=x.id AND x.id=$1`, x.id)
	}
	return err
}

func (x *execution) begin(ctx context.Context, tx pgx.Tx) error {
	var artifact string
	err := tx.QueryRow(ctx, `WITH started AS (UPDATE executions SET status='running',started_at=clock_timestamp(),
 deadline=clock_timestamp()+make_interval(secs=>$2) WHERE id=$1 AND status='queued' RETURNING sha256,id)
 INSERT INTO artifacts(run_id,ordinal,depth,label,emit,sha256,sha1,md5,size,format,header)
 SELECT s.id,0,0,f.name,true,f.sha256,f.sha1,f.md5,f.size,f.format,f.header
 FROM started s JOIN files f USING(sha256) RETURNING artifact_id::text`, x.id, x.Limits.Seconds).Scan(&artifact)
	if err != nil {
		return err
	}
	var next []target
	for _, st := range x.Root.Starts {
		if st.Active {
			next = append(next, target{node: st.ID, artifact: artifact, path: []string{}})
		}
	}
	if len(next) == 0 {
		return abortRun(ctx, tx, x.id, "no_starts")
	}
	return x.schedule(ctx, tx, activation{}, next)
}

// Work that fits into one short transaction never leaves the server.
// A Docker task is leased only when a runner has a free slot.
func claimGraph(ctx context.Context, pool *pgxpool.Pool, external bool) (executor.Assignment, error) {
	var result executor.Assignment
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		c := Claim{WorkerID: uuid.NewString()}
		var remote bool
		err := tx.QueryRow(ctx, `SELECT j.job_id::text,x.id::text,j.task_key,j.kind,j.attempt,j.external_step
   FROM jobs j JOIN executions x ON x.id=j.execution_id
   WHERE j.available_at<=now() AND j.lease_until<=now() AND x.status IN ('queued','running')
   AND (x.deadline IS NULL OR x.deadline>now()) AND `+permitted+`
   AND ((j.external_step AND j.attempt<$2)=$1 OR
     (NOT $1 AND j.external_step AND j.available_at<now()-interval '16 seconds'
     AND NOT EXISTS (SELECT FROM heartbeats WHERE service='runner' AND last_seen>now()-interval '16 seconds')
     AND NOT EXISTS (SELECT FROM jobs live WHERE live.worker_id IS NOT NULL AND live.lease_until>now()
       AND (live.external_step OR live.kind IN ('trial','build','validate')))))
   ORDER BY j.available_at,j.job_id LIMIT 1 FOR UPDATE OF x SKIP LOCKED`, external, maxAttempts).
			Scan(&c.JobID, &c.RunID, &c.Task, &c.Kind, &c.Attempt, &remote)
		if err != nil {
			return err
		}
		x, err := lockExecution(ctx, tx, c.RunID)
		if err != nil {
			return err
		}
		exhausted := c.Attempt >= maxAttempts
		err = tx.QueryRow(ctx, `UPDATE jobs SET attempt=attempt+1,worker_id=$2,binding=NULL,
   lease_until=clock_timestamp()+interval '30 seconds'
   WHERE job_id=$1 AND lease_until<=clock_timestamp() AND attempt=$3 RETURNING attempt`, c.JobID, c.WorkerID, c.Attempt).Scan(&c.Attempt)
		if err != nil {
			return err
		}
		if c.Kind == "run" || c.Kind == "preview" {
			if err = ack(ctx, tx, c); err != nil {
				return err
			}
			return x.begin(ctx, tx)
		}
		a, err := loadActivation(ctx, tx, c)
		if err != nil {
			return err
		}
		if exhausted {
			return x.complete(ctx, tx, c, a, executor.Output{Error: "attempts_exhausted"})
		}
		if !external && remote {
			if c.Attempt < maxAttempts {
				_, err = tx.Exec(ctx, "UPDATE jobs SET worker_id=NULL,available_at=clock_timestamp(),lease_until=clock_timestamp() WHERE job_id=$1", c.JobID)
				return err
			}
			return x.complete(ctx, tx, c, a, executor.Output{Error: "runner_unavailable"})
		}
		if !external {
			return x.complete(ctx, tx, c, a, executor.Output{})
		}
		in, err := x.input(ctx, tx, a)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if len(raw) > executor.MaxStepInput {
			return x.complete(ctx, tx, c, a, executor.Output{Error: "input_limit"})
		}
		_, err = tx.Exec(ctx, "UPDATE jobs SET binding=$2 WHERE job_id=$1", c.JobID, raw)
		result = executor.Assignment{Schema: executor.Schema, Job: c.JobID, Attempt: c.Attempt, Token: c.WorkerID, Operation: c.Task, Kind: "step", Input: in}
		return err
	})
	return result, err
}
func ack(ctx context.Context, tx pgx.Tx, c Claim) error {
	tag, err := tx.Exec(ctx, `DELETE FROM jobs WHERE job_id=$1 AND worker_id=$2 AND attempt=$3 AND lease_until>clock_timestamp()`, c.JobID, c.WorkerID, c.Attempt)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}
func loadActivation(ctx context.Context, tx pgx.Tx, c Claim) (activation, error) {
	a := activation{id: c.Task}
	err := tx.QueryRow(ctx, `UPDATE steps SET started_at=coalesce(started_at,clock_timestamp()),status='running'
  WHERE activation_id=$1 AND run_id=$2 AND status IN ('queued','running')
  RETURNING node_id,start_id,artifact_id::text,instance_path,seq,coalesce(context_head::text,''),context_bytes`, c.Task, c.RunID).
		Scan(&a.node, &a.start, &a.artifact, &a.path, &a.seq, &a.head, &a.used)
	return a, err
}

func graphLoop(ctx context.Context, pool *pgxpool.Pool, watch bool) {
	for ctx.Err() == nil {
		var err error
		wait := 150 * time.Millisecond
		if watch {
			wait = time.Second
			err = expire(ctx, pool)
		} else {
			_, err = claimGraph(ctx, pool, false)
			if err == nil {
				continue
			}
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, ErrLeaseLost) && ctx.Err() == nil {
			log.Printf("graph queue: %T", err)
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
