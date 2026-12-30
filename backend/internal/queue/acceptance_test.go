package queue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only a child test process exits abruptly. Production has no fault flags.
func TestAcceptanceCommitBoundary(t *testing.T) {
	if raw := os.Getenv("AFR_QA_CLAIM"); raw != "" {
		schema := os.Getenv("AFR_QA_SCHEMA")
		var c Claim
		if !regexp.MustCompile("^afr_test_[a-f0-9]{24}$").MatchString(schema) || json.Unmarshal([]byte(raw), &c) != nil {
			t.Fatal("invalid test claim")
		}
		cfg, err := pgxpool.ParseConfig(os.Getenv("AFR_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal("invalid test database")
		}
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		db, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if !check(t, db, "SELECT worker_id=$1 AND attempt=$2 AND lease_until>now() FROM jobs WHERE job_id=$3", c.WorkerID, c.Attempt, c.JobID) {
			t.Fatal("lost lease before checkpoint")
		}
		if os.Getenv("AFR_QA_BOUNDARY") == "before" {
			os.Exit(73)
		}
		if err = qaComplete(t.Context(), db, c); err != nil {
			t.Fatal(err)
		}
		os.Exit(74)
	}
	for _, kind := range []string{"run", "step", "yara_search"} {
		t.Run(kind, func(t *testing.T) {
			n := 0
			if kind == "run" {
				n = 1
			}
			db := pending(t, n)
			ctx := t.Context()
			var schema string
			if err := db.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "step":
				fixtureRun(t, db, 1, 0)
			case "yara_search":
				err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
					_, err := CreateSearch(ctx, tx, "00000000-0000-0000-0000-000000000001", "rule demo { condition: false }")
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			get := func() Claim {
				switch kind {
				case "step":
					return stepClaim(t, db)
				case "yara_search":
					task, err := NextSearch(ctx, db)
					if err != nil {
						t.Fatal(err)
					}
					c := Claim{JobID: task.Job, WorkerID: task.Token, Attempt: task.Attempt, Kind: kind}
					if _, err := SearchContact(ctx, db, &c); err != nil {
						t.Fatal(err)
					}
					return c
				}
				return next(t, db)
			}
			crash := func(c Claim, at string, want int) {
				t.Helper()
				childCtx, stop := context.WithTimeout(ctx, 25*time.Second)
				defer stop()
				raw, err := json.Marshal(c)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestAcceptanceCommitBoundary$")
				cmd.Env = append(os.Environ(), "AFR_QA_SCHEMA="+schema, "AFR_QA_CLAIM="+string(raw), "AFR_QA_BOUNDARY="+at)
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != want {
					t.Fatalf("checkpoint %s: %v %s", at, err, out)
				}
			}
			old := get()
			crash(old, "before", 73)
			// Advance only this job past its deadline, then reacquire normally.
			sql(t, db, "UPDATE jobs SET lease_until=now() WHERE job_id=$1", old.JobID)
			fresh := get()
			if fresh.JobID != old.JobID || fresh.Attempt != old.Attempt+1 {
				t.Fatal("expected redelivery")
			}
			if !errors.Is(qaComplete(ctx, db, old), ErrLeaseLost) {
				t.Fatal("accepted old reply")
			}
			crash(fresh, "after", 74)
			if !errors.Is(qaComplete(ctx, db, fresh), ErrLeaseLost) {
				t.Fatal("accepted duplicate reply")
			}
			switch kind {
			case "step":
				for range 2 {
					if _, err := claimGraph(ctx, db, false); err != nil {
						t.Fatal(err)
					}
				}
				if !check(t, db, `SELECT children=2 AND pending=0 AND status='succeeded' AND
     (SELECT count(*) FROM action_results)=1 AND (SELECT count(*) FROM artifacts WHERE depth=1)=2
     AND (SELECT count(*) FROM search_documents WHERE details->>'action'='true')=1 FROM executions`) {
					t.Fatal("duplicate or lost children")
				}
			case "yara_search":
				if !check(t, db, `SELECT total=1 AND unmatched=1 AND remaining=0 AND
     (SELECT count(*) FROM search_documents WHERE kind='scans')=1 FROM search_jobs`) {
					t.Fatal("scan projection or counter mismatch")
				}
			default:
				if !check(t, db, "SELECT status='succeeded' AND jsonb_array_length(trace)=1 FROM runs") {
					t.Fatal("terminal result lost")
				}
			}
			if !check(t, db, "SELECT NOT EXISTS(SELECT FROM jobs)") {
				t.Fatal("unfinished work")
			}
		})
	}
}

func qaComplete(ctx context.Context, db *pgxpool.Pool, c Claim) error {
	switch c.Kind {
	case "step":
		return CompleteStep(ctx, db, c, answer(c, 2))
	case "yara_search":
		return CompleteSearch(ctx, db, c, executor.Output{Schema: executor.Schema, Attempt: c.Attempt, Payload: json.RawMessage(`{"policy":"ANY","route":"Default","matches":[]}`)})
	default:
		return Finish(ctx, db, c, []Step{{NodeID: "end", Kind: "End"}}, "")
	}
}
