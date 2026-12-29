// Package server provides the team archive API. Handlers return errors to a
// single response boundary so SQL, filesystem and password errors stay private.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/migrate"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const prefix = "/api/v1"

type API struct {
	pool          *pgxpool.Pool
	files         ingest.Service
	origins       map[string]bool
	limiter       attempts
	searchLimiter attempts
}
type problem struct {
	status        int
	code, message string
}

func (p problem) Error() string { return p.code }

var invalid = problem{422, "validation", "Проверьте параметры запроса."}
var denied = problem{403, "forbidden", "Для этой операции недостаточно прав."}
var missing = problem{404, "not_found", "Запись не найдена."}
var unauthorized = problem{401, "unauthorized", "Войдите в систему."}

type response struct {
	status int
	data   any
}

func ok(v any) response { return response{200, v} }

type endpoint func(http.ResponseWriter, *http.Request, principal) (response, error)

func New(pool *pgxpool.Pool, cfg ingest.Config, origins string, spec []byte) http.Handler {
	a := &API{pool: pool, files: ingest.Service{DB: pool, Config: cfg}, origins: map[string]bool{}}
	for _, v := range strings.Split(origins, ",") {
		if v = strings.TrimSpace(v); v != "" && v != "null" {
			a.origins[v] = true
		}
	}
	mux := http.NewServeMux()
	add := func(method, path, role string, browser bool, h endpoint) {
		mux.HandleFunc(method+" "+path, func(w http.ResponseWriter, r *http.Request) {
			var p principal
			var err error
			var out response
			if role != "" {
				p, err = a.authorize(r, browser)
				if err == nil && !p.can(role) {
					err = denied
				}
			}
			if err == nil {
				out, err = h(w, r, p)
			}
			write(w, r, out, err)
		})
	}
	add("GET", "/health/live", "", false, func(http.ResponseWriter, *http.Request, principal) (response, error) {
		return ok(map[string]bool{"ok": true}), nil
	})
	add("GET", "/health/ready", "", false, a.ready)
	add("GET", prefix+"/openapi.json", "", false, func(http.ResponseWriter, *http.Request, principal) (response, error) {
		return ok(json.RawMessage(spec)), nil
	})
	add("POST", prefix+"/auth/login", "", true, a.login)
	add("GET", prefix+"/auth/session", "viewer", true, func(_ http.ResponseWriter, _ *http.Request, p principal) (response, error) { return ok(p), nil })
	add("POST", prefix+"/auth/logout", "viewer", true, a.logout)
	add("POST", prefix+"/auth/password", "viewer", true, a.changePassword)
	add("GET", prefix+"/users", "admin", false, a.listUsers)
	add("POST", prefix+"/users", "admin", false, a.createUser)
	add("PATCH", prefix+"/users/{id}", "admin", false, a.updateUser)
	add("GET", prefix+"/keys", "viewer", true, a.listKeys)
	add("POST", prefix+"/keys", "viewer", true, a.createKey)
	add("DELETE", prefix+"/keys/{id}", "viewer", true, a.revokeKey)
	a.libraryRoutes(add)
	a.graphRoutes(add)
	a.historyRoutes(add)
	a.searchYaraRoutes(add)
	add("POST", prefix+"/search/hashes", "viewer", false, a.archiveSearch(true))
	add("POST", prefix+"/search/query", "viewer", false, a.archiveSearch(false))
	add("GET", prefix+"/status", "viewer", false, a.status)
	add("POST", prefix+"/files", "analyst", false, a.upload)
	add("GET", prefix+"/files", "viewer", false, a.listFiles)
	add("GET", prefix+"/files/{sha256}", "viewer", false, a.getFile)
	add("GET", prefix+"/files/{sha256}/runs", "viewer", false, a.history)
	add("GET", prefix+"/files/{sha256}/uploads", "viewer", false, a.uploads)
	add("POST", prefix+"/files/{sha256}/reanalyze", "analyst", false, a.repeat)
	add("GET", prefix+"/batches/{id}", "viewer", false, a.batch)
	add("GET", prefix+"/runs/{run_id}", "viewer", false, a.getRun)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		r.Header.Set("X-Request-ID", id)
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Bound the lifetime of DB waits independently of HTTP write timeouts.
		ctx, cancel := context.WithTimeout(r.Context(), 165*time.Second)
		defer cancel()
		if _, pat := mux.Handler(r); pat == "" {
			write(w, r, response{}, missing)
			return
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func write(w http.ResponseWriter, r *http.Request, out response, err error) {
	if err != nil {
		id := r.Header.Get("X-Request-ID")
		var input *ingest.Problem
		var p problem
		switch {
		case errors.As(err, &p):
		case errors.As(err, &input):
			p = problem{input.Status, input.Code, input.Message}
		case errors.Is(err, pgx.ErrNoRows):
			p = missing
		default:
			log.Printf("request_id=%s error=%T", id, err)
			p = problem{503, "service_unavailable", "Хранилище или база данных временно недоступны."}
		}
		out = response{p.status, map[string]any{"code": p.code, "message": p.message, "details": map[string]any{}, "request_id": id}}
	}
	if out.status == 204 {
		w.WriteHeader(204)
		return
	}
	b, err := json.Marshal(out.data)
	if err != nil {
		write(w, r, response{}, err)
		return
	}
	w.WriteHeader(out.status)
	_, _ = w.Write(b)
}

func readBody(r *http.Request, dest any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 8193))
	if err != nil {
		return invalid
	}
	if len(b) > 8192 {
		return problem{413, "request_too_large", "Превышен размер запроса."}
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err = d.Decode(dest); err != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

func (a *API) state(ctx context.Context) (map[string]any, bool, error) {
	q, err := queue.Status(ctx, a.pool)
	if err != nil {
		return nil, false, err
	}
	var last *time.Time
	var detail json.RawMessage
	var alive bool
	err = a.pool.QueryRow(ctx, `SELECT last_seen,detail,last_seen>now()-make_interval(secs=>$1)
 FROM heartbeats WHERE service='watcher'`, max(30, a.files.Config.WatchInterval.Seconds()*3)).Scan(&last, &detail, &alive)
	if errors.Is(err, pgx.ErrNoRows) {
		detail = json.RawMessage("{}")
	} else if err != nil {
		return nil, false, err
	}
	return map[string]any{
		"worker":  map[string]any{"alive": q.Workers > 0, "last_seen": q.LastSeen},
		"watcher": map[string]any{"alive": alive, "last_seen": last, "detail": detail},
		"queue":   map[string]int{"queued": q.Depth - q.Active - q.Expired, "running": q.Active, "expired": q.Expired, "oldest_seconds": q.OldestSeconds, "workers": q.Workers},
	}, alive && q.Workers > 0, nil
}
func (a *API) status(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	s, _, err := a.state(r.Context())
	return ok(s), err
}
func (a *API) ready(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := migrate.Check(ctx, a.pool); err != nil {
		return response{}, err
	}
	if err := RequireAdmin(ctx, a.pool); err != nil {
		return response{}, err
	}
	_, ready, err := a.state(ctx)
	if err != nil {
		return response{}, err
	}
	if !ready {
		return response{}, problem{503, "background", "Ожидается сигнал фоновых процессов."}
	}
	f, err := os.CreateTemp(a.files.Config.Store, ".probe-")
	if err != nil {
		return response{}, err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintln(f, "ok")
	if e := f.Close(); err == nil {
		err = e
	}
	return ok(map[string]bool{"ok": true}), err
}
