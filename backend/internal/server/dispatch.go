package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This handler has its own process and listening socket, never the web mux.
func Dispatcher(db *pgxpool.Pool, cfg ingest.Config, secret string) http.Handler {
	a := API{pool: db, files: ingest.Service{DB: db, Config: cfg}}
	var turn atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if len(secret) < 32 || r.Header.Get("Origin") != "" || r.Method != "POST" ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) != 1 {
			w.WriteHeader(403)
			return
		}
		if r.URL.Path == "/next" {
			// Alternate the preferred lane so sustained traffic in either
			// the graph engine or the library cannot block the other.
			var task executor.Assignment
			var err error
			if r.Header.Get("X-Kind") == "yara_search" {
				task, err = queue.NextSearch(r.Context(), db)
			} else if turn.Add(1)%2 == 0 {
				task, err = queue.NextStep(r.Context(), db)
				if errors.Is(err, pgx.ErrNoRows) {
					task, err = a.next(r.Context())
				}
			} else {
				task, err = a.next(r.Context())
				if errors.Is(err, pgx.ErrNoRows) {
					task, err = queue.NextStep(r.Context(), db)
				}
			}
			if errors.Is(err, pgx.ErrNoRows) {
				w.WriteHeader(204)
				return
			}
			if err != nil {
				w.WriteHeader(503)
				return
			}
			_ = json.NewEncoder(w).Encode(task)
			return
		}
		if r.URL.Path != "/input" && r.URL.Path != "/pulse" && r.URL.Path != "/complete" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("X-Kind") == "step" {
			a.dispatchStep(w, r)
			return
		}
		var out executor.Output
		if r.URL.Path == "/complete" {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
			if err != nil || len(raw) >= 2<<20 || json.Unmarshal(raw, &out) != nil || out.Schema != executor.Schema || out.Duration < 0 ||
				len(out.Logs) > executor.MaxLog || len(out.Payload) > executor.MaxResult || len(out.Error) > 80 ||
				(out.Error == "") == (len(out.Payload) == 0) {
				w.WriteHeader(400)
				return
			}
		}
		if r.Header.Get("X-Kind") == "yara_search" {
			a.dispatchSearch(w, r, out)
			return
		}
		ctx := r.Context()
		var c queue.Claim
		var role, required string
		var sample *string
		var size int64
		c.JobID = r.Header.Get("X-Job")
		c.Attempt, _ = strconv.Atoi(r.Header.Get("X-Attempt"))
		err := db.QueryRow(ctx, `UPDATE operations o SET last_contact=clock_timestamp()
 FROM jobs j,users u WHERE j.job_id=$1 AND j.attempt=$2 AND j.task_key=o.id::text AND j.kind=o.kind
 AND j.worker_id IS NOT NULL AND j.lease_until>clock_timestamp() AND o.ticket=$3
 AND o.dispatched_at IS NOT NULL AND o.actor=u.id AND u.enabled AND o.expires_at>now()
 RETURNING j.worker_id,j.task_key,j.kind,u.role,o.required_role,o.sample,
 coalesce((SELECT size FROM files WHERE sha256=o.sample),0)`, c.JobID, c.Attempt, r.Header.Get("X-Ticket")).Scan(&c.WorkerID, &c.Task, &c.Kind, &role, &required, &sample, &size)
		if err != nil || roles[role] < roles[required] {
			w.WriteHeader(409)
			return
		}
		switch r.URL.Path {
		case "/input":
			if sample == nil {
				w.WriteHeader(404)
				return
			}
			f, err := a.files.OpenVerified(*sample, size)
			if err != nil {
				w.WriteHeader(409)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			_, _ = io.Copy(w, f)
			return
		case "/complete":
			if out.Attempt != c.Attempt {
				w.WriteHeader(409)
				return
			}
			raw, _ := json.Marshal(out)
			if err = queue.CompleteOperation(ctx, db, c, out.Error, raw, out.Payload); err != nil {
				w.WriteHeader(409)
				return
			}
		}
		w.WriteHeader(204)
	})
}
func (a *API) next(ctx context.Context) (executor.Assignment, error) {
	d := executor.Assignment{Schema: executor.Schema}
	err := a.pool.QueryRow(ctx, `WITH pending AS (
 SELECT o.id,j.job_id,j.attempt FROM operations o JOIN jobs j ON j.task_key=o.id::text AND j.kind=o.kind
 JOIN users u ON u.id=o.actor
 WHERE o.ticket IS NOT NULL AND o.dispatched_at IS NULL AND j.worker_id IS NOT NULL
 AND j.lease_until>clock_timestamp() AND o.expires_at>now() AND u.enabled AND
 (u.role='admin' OR u.role=o.required_role OR u.role='editor' AND o.required_role='analyst')
 ORDER BY o.claimed_at LIMIT 1 FOR UPDATE OF o SKIP LOCKED)
 UPDATE operations o SET dispatched_at=clock_timestamp(),last_contact=clock_timestamp()
 FROM pending p WHERE o.id=p.id RETURNING p.job_id::text,p.attempt,o.ticket::text,o.id::text,o.kind,o.request`).
		Scan(&d.Job, &d.Attempt, &d.Token, &d.Operation, &d.Kind, &d.Input)
	return d, err
}
