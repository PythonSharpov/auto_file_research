package queue

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only files visible to this INSERT belong to the scan, including when a new
// upload commits between the snapshot and the enqueue below.
func CreateSearch(ctx context.Context, tx pgx.Tx, author, source string) (string, error) {
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO search_jobs(author_id,source,engine)
 VALUES($1,$2,$3) RETURNING job_id::text`, author, source, executor.YaraEngine).Scan(&id); err != nil {
		return "", err
	}
	snapshot, err := tx.Exec(ctx, `INSERT INTO search_results(job_id,sha256) SELECT $1,sha256 FROM files`, id)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE search_jobs SET total=$2 WHERE job_id=$1`, id, snapshot.RowsAffected()); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO jobs(kind,task_key,attempt)
 SELECT 'yara_search',job_id::text||'/'||sha256,0 FROM search_results WHERE job_id=$1`, id)
	return id, err
}

// All finalizers lock the scan first, then its leases. A competing completion
// may win before cancellation, but cannot overwrite an already cancelled row.
func CancelSearch(ctx context.Context, tx pgx.Tx, id string) error {
	var left int64
	if err := tx.QueryRow(ctx, "SELECT remaining FROM search_jobs WHERE job_id=$1 FOR UPDATE", id).Scan(&left); err != nil || left == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM jobs j USING search_results r
 WHERE r.job_id=$1 AND r.outcome IS NULL AND j.kind='yara_search'
 AND j.task_key=r.job_id::text||'/'||r.sha256`, id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE search_results SET outcome='cancelled',checked_at=clock_timestamp()
 WHERE job_id=$1 AND outcome IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != left {
		return ErrLeaseLost
	}
	_, err = tx.Exec(ctx, "UPDATE search_jobs SET cancelled=remaining WHERE job_id=$1", id)
	return err
}

// NextSearch runs only on the dedicated runner lane. SKIP LOCKED applies to
// both rows. Only the short assignment transaction holds their locks.
func NextSearch(ctx context.Context, pool *pgxpool.Pool) (executor.Assignment, error) {
	var task executor.Assignment
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var id, job, source, engine string
		var attempt int
		var m executor.Metadata
		err := tx.QueryRow(ctx, `SELECT j.job_id::text,j.attempt,s.job_id::text,s.source,s.engine,f.sha256,f.size
 FROM jobs j JOIN search_jobs s ON s.job_id=CASE WHEN j.kind='yara_search' THEN split_part(j.task_key,'/',1)::uuid END
 JOIN search_results r ON r.job_id=s.job_id AND r.sha256=split_part(j.task_key,'/',2) AND r.outcome IS NULL
 JOIN files f ON f.sha256=r.sha256
 WHERE j.kind='yara_search' AND j.available_at<=now() AND j.lease_until<=now() AND s.remaining>0
 ORDER BY j.available_at,j.job_id LIMIT 1 FOR UPDATE OF s,j SKIP LOCKED`).Scan(&job, &attempt, &id, &source, &engine, &m.SHA256, &m.Size)
		if err != nil {
			return err
		}
		code := ""
		switch {
		case attempt >= maxAttempts:
			code = "attempts_exhausted"
		case m.Size < 0 || m.Size > executor.MaxBytes:
			code = "input_limit"
		case engine != executor.YaraEngine:
			code = "engine_mismatch"
		}
		if code != "" {
			if _, err = tx.Exec(ctx, "DELETE FROM jobs WHERE job_id=$1", job); err != nil {
				return err
			}
			return saveSearch(ctx, tx, id, m.SHA256, executor.Output{Error: code})
		}
		task = executor.Assignment{Schema: executor.Schema, Kind: "yara_search", Job: job, Operation: id, Attempt: attempt + 1, Token: uuid.NewString(),
			Input: executor.Input{Kind: "yara", Policy: "ANY", Rules: []executor.Rule{{ID: id, Source: source}}, Metadata: &m, Previous: []executor.Previous{}}}
		_, err = tx.Exec(ctx, `UPDATE jobs SET worker_id=$2,attempt=attempt+1,lease_until=clock_timestamp()+interval '30 seconds'
 WHERE job_id=$1`, job, task.Token)
		return err
	})
	if err == nil && task.Job == "" {
		err = pgx.ErrNoRows
	}
	return task, err
}

// Contact fences /input and /pulse. The caller cannot supply a path or a hash.
func SearchContact(ctx context.Context, pool *pgxpool.Pool, c *Claim) (executor.Metadata, error) {
	var m executor.Metadata
	err := pool.QueryRow(ctx, lockDispatch+`
 UPDATE jobs j SET lease_until=clock_timestamp()+interval '30 seconds'
 FROM held h JOIN files f ON f.sha256=split_part(h.task_key,'/',2)
 WHERE j.job_id=h.job_id AND h.lease_until>clock_timestamp()
 RETURNING j.task_key,f.sha256,f.size`, c.JobID, c.Attempt, c.WorkerID, "yara_search").Scan(&c.Task, &m.SHA256, &m.Size)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrLeaseLost
	}
	return m, err
}

// Completion checks the token, attempt and expiry again after taking the scan
// lock. A lost lease rolls back the index and counters with its result.
func CompleteSearch(ctx context.Context, pool *pgxpool.Pool, c Claim, out executor.Output) error {
	id, sha, ok := strings.Cut(c.Task, "/")
	if !ok || c.Kind != "yara_search" || out.Attempt != c.Attempt || out.Schema != executor.Schema || out.Duration < 0 {
		return ErrLeaseLost
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		lock, err := tx.Exec(ctx, "SELECT 1 FROM search_jobs WHERE job_id=$1 AND remaining>0 FOR UPDATE", id)
		if err != nil {
			return err
		}
		if lock.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		const lease = ` WHERE job_id=$1 AND task_key=$2 AND kind='yara_search' AND worker_id=$3 AND attempt=$4 AND lease_until>clock_timestamp()`
		args := []any{c.JobID, c.Task, c.WorkerID, c.Attempt}
		tag, err := tx.Exec(ctx, lockDispatch+`
 SELECT 1 FROM held WHERE task_key=$5 AND lease_until>clock_timestamp()`, c.JobID, c.Attempt, c.WorkerID, c.Kind, c.Task)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if temporary(out.Error) && c.Attempt < maxAttempts {
			tag, err := tx.Exec(ctx, `UPDATE jobs SET worker_id=NULL,lease_until=clock_timestamp(),
    available_at=clock_timestamp()+make_interval(secs=>attempt)`+lease, args...)
			if err == nil && tag.RowsAffected() != 1 {
				return ErrLeaseLost
			}
			return err
		}
		if err = saveSearch(ctx, tx, id, sha, out); err != nil {
			return err
		}
		tag, err = tx.Exec(ctx, "DELETE FROM jobs"+lease, args...)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return err
	})
}

var scanName = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]{0,127}$")

// An empty list is a valid negative result only for the expected namespace,
// policy and route. Never persist free-form executor errors or diagnostics.
func scanOutcome(id string, out executor.Output) (string, []string, string) {
	empty := []string{}
	switch out.Error {
	case "":
	case "attempts_exhausted", "engine_mismatch", "input_limit", "yara_timeout", "missing_original", "corrupt_original", "runner_unavailable", "input_unavailable", "isolation_unavailable", "memory_limit", "output_limit":
		return "error", empty, out.Error
	default:
		return "error", empty, "engine_error"
	}
	var result struct {
		Policy, Route string
		Matches       []struct {
			ID    string
			Rules []string
		}
	}
	if executor.Decode(out.Payload, &result) == nil && result.Policy == "ANY" && result.Matches != nil {
		if result.Route == "Default" && len(result.Matches) == 0 {
			return "no_match", empty, ""
		}
		if result.Route == "Match" && len(result.Matches) == 1 {
			m := result.Matches[0]
			if m.ID == id && len(m.Rules) > 0 {
				for _, rule := range m.Rules {
					if !scanName.MatchString(rule) {
						return "error", empty, "engine_error"
					}
				}
				return "match", m.Rules, ""
			}
		}
	}
	return "error", empty, "engine_error"
}

func saveSearch(ctx context.Context, tx pgx.Tx, id, sha string, out executor.Output) error {
	outcome, rules, code := scanOutcome(id, out)
	tag, err := tx.Exec(ctx, `UPDATE search_results SET checked_at=clock_timestamp(),outcome=$3,rules=$4,error_code=$5,duration_ms=$6
 WHERE job_id=$1 AND sha256=$2 AND outcome IS NULL`, id, sha, outcome, rules, code, out.Duration)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	if err = search.IndexScan(ctx, tx, id, sha); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE search_jobs SET matched=matched+($2='match')::int,
 unmatched=unmatched+($2='no_match')::int,errors=errors+($2='error')::int WHERE job_id=$1`, id, outcome)
	return err
}
