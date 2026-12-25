package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var hashRE = regexp.MustCompile("^[a-f0-9]{64}$")
var keyRE = regexp.MustCompile("^[a-zA-Z0-9_.:-]{1,128}$")
var badCursor = problem{422, "bad_cursor", "Некорректный курсор."}

func validID(s string) bool { v, err := uuid.Parse(s); return err == nil && v.String() == s }
func requestKey(r *http.Request, required bool) (string, error) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) == 0 && !required {
		return "", nil
	}
	if len(keys) != 1 || !keyRE.MatchString(keys[0]) {
		return "", invalid
	}
	return keys[0], nil
}
func (a *API) upload(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	key, err := requestKey(r, false)
	if err != nil {
		return response{}, err
	}
	channel := "rest"
	if p.session != "" {
		channel = "web"
	}
	batch, err := a.files.Upload(r, p.User.ID, channel, key)
	return response{202, batch}, err
}
func (a *API) batch(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	id := r.PathValue("id")
	if !validID(id) {
		return response{}, invalid
	}
	b, err := a.files.Batch(r.Context(), id)
	return ok(b), err
}
func (a *API) repeat(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	h := r.PathValue("sha256")
	if !hashRE.MatchString(h) {
		return response{}, invalid
	}
	key, err := requestKey(r, true)
	if err != nil {
		return response{}, err
	}
	id, err := a.files.Reanalyze(r.Context(), p.User.ID, h, key, r.Header.Get("X-Request-ID"))
	return response{202, map[string]string{"run_id": id}}, err
}

// Explicit projections prevent exposing snapshots, secret fields or idempotency keys.
const runSQL = `SELECT r.run_id,r.sha256,r.reason,r.status,r.version,r.created_at,r.started_at,r.finished_at,
 r.trace,r.error_code,r.requested_by,u.login AS requested_by_login FROM runs r JOIN users u ON u.id=r.requested_by `
const cardsSQL = `SELECT f.name,f.sha256,f.sha1,f.md5,f.format,f.mime,f.header,f.parse_status,f.warning,f.size,f.created_at,
 to_jsonb(latest) AS latest_run FROM files f LEFT JOIN LATERAL (` + runSQL + `WHERE r.sha256=f.sha256
 ORDER BY r.created_at DESC,r.run_id DESC LIMIT 1) latest ON true `

func (a *API) one(ctx context.Context, query, arg string) (response, error) {
	var item json.RawMessage
	err := a.pool.QueryRow(ctx, "SELECT to_jsonb(t) FROM ("+query+") t", arg).Scan(&item)
	return ok(item), err
}
func (a *API) getFile(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	h := r.PathValue("sha256")
	if !hashRE.MatchString(h) {
		return response{}, invalid
	}
	return a.one(r.Context(), cardsSQL+"WHERE f.sha256=$1", h)
}
func (a *API) getRun(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	id := r.PathValue("run_id")
	if !validID(id) {
		return response{}, invalid
	}
	return a.one(r.Context(), runSQL+"WHERE r.run_id=$1", id)
}

func limitFor(r *http.Request) (int, error) {
	if !r.URL.Query().Has("limit") {
		return 25, nil
	}
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 || n > 100 {
		return 0, invalid
	}
	return n, nil
}

// Each subquery orders by a timestamp and a unique key. Look ahead one
// element to decide whether to expose the last returned key to the caller.
func (a *API) page(ctx context.Context, n int, sql, key string, args ...any) (response, error) {
	rows, err := a.pool.Query(ctx, "SELECT to_jsonb(t),"+key+" FROM ("+sql+") t", args...)
	if err != nil {
		return response{}, err
	}
	defer rows.Close()
	items := make([]json.RawMessage, 0, n)
	var next *string
	var last string
	for rows.Next() {
		if len(items) == n {
			next = &last
			break
		}
		var item json.RawMessage
		if err = rows.Scan(&item, &last); err != nil {
			return response{}, err
		}
		items = append(items, item)
	}
	return ok(map[string]any{"items": items, "next_cursor": next}), rows.Err()
}
func cursorError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return badCursor
	}
	return err
}
func (a *API) listFiles(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	n, err := limitFor(r)
	if err != nil {
		return response{}, err
	}
	ctx := r.Context()
	sql := cardsSQL
	args := []any{n + 1}
	if cur := r.URL.Query().Get("cursor"); cur != "" {
		if !hashRE.MatchString(cur) {
			return response{}, badCursor
		}
		var t time.Time
		if err = a.pool.QueryRow(ctx, "SELECT created_at FROM files WHERE sha256=$1", cur).Scan(&t); err != nil {
			return response{}, cursorError(err)
		}
		sql += "WHERE (f.created_at,f.sha256)<($2,$3) "
		args = append(args, t, cur)
	}
	return a.page(ctx, n, sql+"ORDER BY f.created_at DESC,f.sha256 DESC LIMIT $1", "t.sha256", args...)
}
func (a *API) parent(r *http.Request) (string, error) {
	h := r.PathValue("sha256")
	if !hashRE.MatchString(h) {
		return "", invalid
	}
	var found bool
	err := a.pool.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM files WHERE sha256=$1)", h).Scan(&found)
	if err == nil && !found {
		return "", missing
	}
	return h, err
}
func (a *API) history(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	h, err := a.parent(r)
	if err != nil {
		return response{}, err
	}
	n, err := limitFor(r)
	if err != nil {
		return response{}, err
	}
	ctx := r.Context()
	sql := runSQL + "WHERE r.sha256=$1 "
	args := []any{h, n + 1}
	if cur := r.URL.Query().Get("cursor"); cur != "" {
		if !validID(cur) {
			return response{}, badCursor
		}
		var t time.Time
		if err = a.pool.QueryRow(ctx, "SELECT created_at FROM runs WHERE sha256=$1 AND run_id=$2", h, cur).Scan(&t); err != nil {
			return response{}, cursorError(err)
		}
		sql += "AND (r.created_at,r.run_id)<($3,$4) "
		args = append(args, t, cur)
	}
	return a.page(ctx, n, sql+"ORDER BY r.created_at DESC,r.run_id DESC LIMIT $2", "t.run_id::text", args...)
}

const uploadsSQL = `SELECT b.batch_id,i.position,i.name,i.status,b.actor_id,b.actor_login,b.channel,b.created_at
 FROM batch_items i JOIN batches b ON b.batch_id=i.batch_id WHERE i.sha256=$1 AND i.status IN ('new','duplicate') `

func (a *API) uploads(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	h, err := a.parent(r)
	if err != nil {
		return response{}, err
	}
	n, err := limitFor(r)
	if err != nil {
		return response{}, err
	}
	ctx := r.Context()
	sql := uploadsSQL
	args := []any{h, n + 1}
	if cur := r.URL.Query().Get("cursor"); cur != "" {
		id, pos, _ := strings.Cut(cur, ":")
		i, e := strconv.ParseInt(pos, 10, 32)
		if !validID(id) || e != nil || i < 0 {
			return response{}, badCursor
		}
		var t time.Time
		if err = a.pool.QueryRow(ctx, "SELECT created_at FROM ("+uploadsSQL+"AND b.batch_id=$2 AND i.position=$3) x", h, id, i).Scan(&t); err != nil {
			return response{}, cursorError(err)
		}
		sql += "AND (b.created_at,b.batch_id,i.position)<($3,$4,$5) "
		args = append(args, t, id, i)
	}
	return a.page(ctx, n, sql+"ORDER BY b.created_at DESC,b.batch_id DESC,i.position DESC LIMIT $2", "t.batch_id::text||':'||t.position::text", args...)
}
