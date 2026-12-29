package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (a *API) searchYaraRoutes(add func(string, string, string, bool, endpoint)) {
	const base = prefix + "/search/yara"
	var starts attempts
	add("POST", base, "analyst", false, func(w http.ResponseWriter, r *http.Request, p principal) (response, error) {
		return a.startSearch(w, r, p, &starts)
	})
	add("GET", base, "viewer", false, a.scanPage)
	add("GET", base+"/{job_id}", "viewer", false, a.scanSummary)
	add("GET", base+"/{job_id}/results", "viewer", false, a.scanPage)
	add("POST", base+"/{job_id}/cancel", "analyst", false, a.stopSearch)
}

var runnerUnavailable = problem{503, "runner_unavailable", "Изолированный исполнитель YARA недоступен. Повторите попытку позже."}

func (a *API) startSearch(w http.ResponseWriter, r *http.Request, p principal, starts *attempts) (response, error) {
	ctx := r.Context()
	key, err := requestKey(r, false)
	if err != nil {
		return response{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, executor.MaxContext+1))
	if err != nil || len(raw) > executor.MaxContext {
		return response{}, invalid
	}
	// Replays must work even while the executor is offline. The final mutate
	// takes the per-key lock and checks again after concurrent validations.
	if key != "" {
		var fingerprint string
		var data json.RawMessage
		err = a.pool.QueryRow(ctx, `SELECT fingerprint,response->'data' FROM library_requests
 WHERE actor=$1 AND path=$2 AND key=$3`, p.User.ID, r.URL.Path, key).Scan(&fingerprint, &data)
		if err == nil {
			if fingerprint != digest(string(raw)) {
				return response{}, conflict
			}
			return response{202, data}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return response{}, err
		}
	}
	var in struct {
		Source string `json:"source"`
	}
	if executor.Decode(raw, &in) != nil || strings.TrimSpace(in.Source) == "" || len(in.Source) > 262144 {
		return response{}, problem{422, "yara_source", "Введите правило YARA размером до 256 КиБ."}
	}
	if !starts.admit(p.User.ID) {
		return response{}, tooMany
	}
	out, err := a.validateSearch(r, p, in.Source)
	if err != nil || out.status != 0 {
		return out, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return a.mutate(func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, _ []byte) (response, error) {
		id, err := queue.CreateSearch(ctx, tx, p.User.ID, in.Source)
		if err != nil {
			return response{}, err
		}
		return response{202, map[string]string{"job_id": id}}, logEvent(r, tx, p.User.ID, "search.start", id)
	})(w, r, p)
}

// The same isolated validate operation used by library entries receives
// source only. No transaction or database connection spans the wait.
func (a *API) validateSearch(r *http.Request, p principal, source string) (response, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	var op string
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		input := executor.Input{Kind: "yara", Policy: "ANY", Rules: []executor.Rule{{ID: uuid.NewString(), Source: source}}, Previous: []executor.Previous{}}
		var err error
		op, err = enqueue(ctx, tx, p, r, "validate", "analyst", "", input)
		return err
	})
	if err != nil {
		return response{}, err
	}
	defer a.discardValidation(op)
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return response{}, runnerUnavailable
		case <-ticker.C:
			var status, code string
			var result json.RawMessage
			if err := a.pool.QueryRow(ctx, "SELECT status,error_code,result FROM operations WHERE id=$1", op).Scan(&status, &code, &result); err != nil {
				return response{}, runnerUnavailable
			}
			if status == "queued" || status == "running" {
				continue
			}
			var out executor.Output
			if json.Unmarshal(result, &out) != nil || out.Schema != executor.Schema {
				return response{}, runnerUnavailable
			}
			if status == "succeeded" && out.Error == "" {
				// A compiler run receives no sample, so only a verified empty
				// match list can be a successful validation response.
				var result struct {
					Policy, Route string
					Matches       []json.RawMessage
				}
				if executor.Decode(out.Payload, &result) != nil || result.Policy != "ANY" || result.Route != "Default" || result.Matches == nil || len(result.Matches) != 0 {
					return response{}, runnerUnavailable
				}
				return response{}, nil
			}
			if code != "yara_syntax" {
				return response{}, runnerUnavailable
			}
			message := "Ошибка синтаксиса YARA."
			if out.Line > 0 {
				message = fmt.Sprintf("Ошибка синтаксиса YARA в строке %d.", out.Line)
			}
			return response{422, map[string]any{"code": code, "message": message, "details": map[string]int{"line": out.Line}, "request_id": r.Header.Get("X-Request-ID")}}, nil
		}
	}
}

// Fence a timed-out compiler and discard its transient input. The operation
// tombstone remains. Normal retention cleanup also covers process crashes.
func (a *API) discardValidation(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM jobs WHERE kind='validate' AND task_key=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE operations SET request=NULL,result=NULL,ticket=NULL,status='expired',expires_at=now()
 WHERE id=$1 AND kind='validate' AND revision IS NULL`, id)
		return err
	})
}

const scanSQL = `SELECT job_id,author_id,created_at,engine,total,matched,unmatched,errors,cancelled,remaining,
 CASE WHEN remaining>0 THEN 'running' WHEN cancelled>0 THEN 'cancelled' ELSE 'completed' END AS status FROM search_jobs `

func (a *API) scanSummary(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	id := r.PathValue("job_id")
	if !validID(id) {
		return response{}, invalid
	}
	return a.one(r.Context(), scanSQL+"WHERE job_id=$1", id)
}

func (a *API) stopSearch(w http.ResponseWriter, r *http.Request, p principal) (response, error) {
	id := r.PathValue("job_id")
	if !validID(id) {
		return response{}, invalid
	}
	ctx := r.Context()
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		var author string
		if err := tx.QueryRow(ctx, "SELECT author_id::text FROM search_jobs WHERE job_id=$1", id).Scan(&author); err != nil {
			return err
		}
		if author != p.User.ID && !p.can("admin") {
			return denied
		}
		if err := queue.CancelSearch(ctx, tx, id); err != nil {
			return err
		}
		return logEvent(r, tx, p.User.ID, "search.cancel", id)
	})
	if err != nil {
		return response{}, err
	}
	return a.scanSummary(w, r, p)
}

func (a *API) scanPage(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	n, err := limitFor(r)
	if err != nil {
		return response{}, err
	}
	q := r.URL.Query()
	id, outcome, sha := r.PathValue("job_id"), q.Get("outcome"), q.Get("sha256")
	for k, v := range q {
		if len(v) != 1 || k != "limit" && k != "cursor" && (id == "" || k != "sha256" && k != "outcome") {
			return response{}, invalid
		}
	}
	if id != "" && !validID(id) || q.Has("sha256") && !hashRE.MatchString(sha) {
		return response{}, invalid
	}
	if q.Has("outcome") {
		switch outcome {
		case "match", "no_match", "error", "cancelled":
		default:
			return response{}, invalid
		}
	}
	params := []any{"search/yara", id, outcome, sha, n}
	var after struct {
		Key string
		At  time.Time
	}
	if cursor := q.Get("cursor"); cursor != "" {
		if err := readSearchCursor(cursor, params, &after); err != nil {
			return response{}, err
		}
	}
	ctx := r.Context()
	var rows pgx.Rows
	if id == "" {
		rows, err = a.pool.Query(ctx, `SELECT to_jsonb(t),job_id::text,created_at FROM (`+scanSQL+`
    WHERE $1::text='' OR (created_at,job_id)<($2,nullif($1,'')::uuid)
    ORDER BY created_at DESC,job_id DESC LIMIT $3) t`, after.Key, after.At, n+1)
	} else {
		var exists bool
		if err = a.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM search_jobs WHERE job_id=$1)", id).Scan(&exists); err != nil {
			return response{}, err
		}
		if !exists {
			return response{}, missing
		}
		rows, err = a.pool.Query(ctx, `SELECT to_jsonb(t),sha256,checked_at FROM (
    SELECT sha256,outcome,rules,error_code,checked_at,duration_ms FROM search_results
    WHERE job_id=$1 AND outcome IS NOT NULL AND ($2='' OR outcome=$2)
    AND ($3::text='' OR sha256=$3) AND sha256>$4 ORDER BY sha256 LIMIT $5) t`, id, outcome, sha, after.Key, n+1)
	}
	if err != nil {
		return response{}, err
	}
	defer rows.Close()
	items := make([]json.RawMessage, 0, n)
	next := ""
	for rows.Next() {
		if len(items) == n {
			next = signSearchCursor(params, after)
			break
		}
		var data json.RawMessage
		if err = rows.Scan(&data, &after.Key, &after.At); err != nil {
			return response{}, err
		}
		items = append(items, data)
	}
	return ok(map[string]any{"items": items, "next_cursor": next}), rows.Err()
}
