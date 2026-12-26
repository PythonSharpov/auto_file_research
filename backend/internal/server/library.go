package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/jackc/pgx/v5"
)

type change func(context.Context, pgx.Tx, principal, *http.Request, []byte) (response, error)

var conflict = problem{409, "conflict", "Версия недоступна или операция уже выполняется."}

func (a *API) libraryRoutes(add func(string, string, string, bool, endpoint)) {
	for _, cat := range []string{"modules", "rules", "environments", "runtimes"} {
		path := prefix + "/" + cat
		role := "editor"
		if cat == "environments" || cat == "runtimes" {
			role = "admin"
		}
		add("GET", path, "viewer", false, libraryList(a, cat))
		add("GET", path+"/{id}", "viewer", false, libraryList(a, cat))
		add("POST", path, role, false, a.mutate(saveRevision(cat)))
		add("POST", path+"/{id}/archive", "admin", false, a.mutate(modify(cat, "archive")))
		if role == "editor" {
			add("POST", path+"/{id}/validate", "editor", false, a.mutate(modify(cat, "validate")))
			add("POST", path+"/{id}/publish", "admin", false, a.mutate(modify(cat, "publish")))
		}
	}
	add("GET", prefix+"/runtimes/catalog", "admin", false, func(http.ResponseWriter, *http.Request, principal) (response, error) {
		return ok(map[string]any{"images": executor.Images, "packages": executor.Wheels}), nil
	})
	add("POST", prefix+"/trials", "analyst", false, a.mutate(startTrial))
	add("GET", prefix+"/trials/{id}", "analyst", false, a.operation)
	add("POST", prefix+"/trials/{id}/cancel", "analyst", false, a.mutate(cancelOperation))
}

// Idempotency, role check, audit and the initial job are one commit.
func (a *API) mutate(fn change) endpoint {
	return func(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
		var out response
		limit := executor.MaxContext
		if strings.HasPrefix(r.URL.Path, prefix+"/graphs") || strings.HasPrefix(r.URL.Path, prefix+"/groups") || strings.HasPrefix(r.URL.Path, prefix+"/yara/") {
			limit = 8 << 20
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, int64(limit+1)))
		key, keyErr := requestKey(r, false)
		if err != nil || len(data) > limit || !utf8.Valid(data) || keyErr != nil {
			return out, invalid
		}
		if len(data) == 0 {
			data = []byte("{}")
		}
		if id := r.PathValue("id"); id != "" && !validID(id) {
			return out, missing
		}
		ctx := r.Context()

		err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
			var active bool
			if err := tx.QueryRow(ctx, `SELECT enabled AND role=$2 AND
 (EXISTS (SELECT 1 FROM sessions WHERE user_id=u.id AND digest=$3 AND expires_at>now())
 OR EXISTS (SELECT 1 FROM api_keys WHERE user_id=u.id AND digest=$4 AND revoked_at IS NULL AND expires_at>now()))
 FROM users u WHERE id=$1 FOR SHARE`, p.User.ID, p.User.Role, p.session, p.key).Scan(&active); err != nil {
				return err
			}
			if !active {
				return denied
			}
			if key != "" {
				if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))", p.User.ID, r.URL.Path+key); err != nil {
					return err
				}
				var old string
				var cached json.RawMessage
				err := tx.QueryRow(ctx, `SELECT fingerprint,response FROM library_requests WHERE actor=$1 AND path=$2 AND key=$3`, p.User.ID, r.URL.Path, key).Scan(&old, &cached)
				if err == nil {
					if old != digest(string(data)) {
						return conflict
					}
					var replay struct {
						Status int
						Data   json.RawMessage
					}
					if err = json.Unmarshal(cached, &replay); err != nil {
						return err
					}
					out = response{replay.Status, replay.Data}
					return nil
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			out, err = fn(ctx, tx, p, r, data)
			if err != nil {
				return err
			}
			if key != "" && out.status < 400 {
				_, err = tx.Exec(ctx, `INSERT INTO library_requests VALUES($1,$2,$3,$4,$5)`, p.User.ID, r.URL.Path, key, digest(string(data)), map[string]any{"status": out.status, "data": out.data})
			}
			return err
		})
		return out, err
	}
}

const card = `SELECT jsonb_build_object('id',r.id,'entry_id',l.id,'name',l.name,'version',r.version,
 'description',r.description,'source',r.source,'purpose',r.purpose,'routes',r.routes,'environment',r.environment,
 'checksum',r.checksum,'spec',r.spec,'author',r.author,'created_at',r.created_at,'status',s.status,
 'error_code',s.error_code,'manifest',s.manifest,'published',s.published_at IS NOT NULL,'archived',l.archived)
 FROM library l JOIN revisions r ON r.entry=l.id JOIN revision_state s ON s.revision=r.id `

func libraryList(a *API, cat string) endpoint {
	return func(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
		q := r.URL.Query()
		id, cursor := r.PathValue("id"), q.Get("cursor")
		if id != "" && !validID(id) || cursor != "" && !validID(cursor) {
			return response{}, invalid
		}
		drafts := p.can("editor")
		if cat == "runtimes" || cat == "environments" {
			drafts = p.can("admin")
		}
		args := []any{cat, drafts}
		sql := card + `WHERE l.category=$1 AND ($2 OR s.published_at IS NOT NULL OR (s.status='ready' AND l.category IN ('environments','runtimes'))) `
		if id != "" {
			var data json.RawMessage
			err := a.pool.QueryRow(r.Context(), sql+"AND r.id=$3", cat, drafts, id).Scan(&data)
			return ok(data), err
		}
		sql += `AND NOT l.archived AND strpos(lower(l.name),lower($3))>0 AND ($4='' OR r.purpose=$4)
 AND (nullif($5,'') IS NULL OR (r.created_at,r.id)<(SELECT created_at,id FROM revisions WHERE id=nullif($5,'')::uuid))
 ORDER BY r.created_at DESC,r.id DESC LIMIT 26`
		args = append(args, q.Get("q"), q.Get("purpose"), cursor)
		rows, err := a.pool.Query(r.Context(), sql, args...)
		if err != nil {
			return response{}, err
		}
		items, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		var next *string
		if len(items) > 25 {
			var last struct{ ID string }
			_ = json.Unmarshal(items[24], &last)
			next = &last.ID
			items = items[:25]
		}
		if items == nil {
			items = []json.RawMessage{}
		}
		return ok(map[string]any{"items": items, "next_cursor": next}), err
	}
}

type draft struct {
	Entry        string   `json:"entry_id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Purpose      string   `json:"purpose"`
	Source       string   `json:"source"`
	Routes       []string `json:"routes"`
	Environment  string   `json:"environment"`
	Python       string   `json:"python"`
	Requirements string   `json:"requirements"`
}

func saveRevision(cat string) change {
	return func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
		var d draft
		if executor.Decode(data, &d) != nil || strings.TrimSpace(d.Name) == "" || utf8.RuneCountInString(d.Name) > 120 ||
			len(d.Requirements) > 262144 || len(d.Source) > 262144 || len(d.Description) > 4096 || !executor.Routes(d.Routes) || d.Entry != "" && !validID(d.Entry) {
			return response{}, invalid
		}
		if d.Routes == nil {
			d.Routes = []string{}
		}
		spec := executor.Input{Previous: []executor.Previous{}}
		var buildKey *string
		status := "draft"
		switch cat {
		case "modules":
			if d.Purpose != "condition" && d.Purpose != "action" || d.Purpose == "action" && len(d.Routes) > 0 {
				return response{}, invalid
			}
			if d.Environment != "" {
				if !validID(d.Environment) {
					return response{}, invalid
				}
				var ready bool
				err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM revisions r JOIN library l ON l.id=r.entry JOIN revision_state s ON s.revision=r.id
 WHERE r.id=$1 AND l.category IN ('environments','runtimes') AND s.status='ready' AND NOT l.archived)`, d.Environment).Scan(&ready)
				if err != nil {
					return response{}, err
				}
				if !ready {
					return response{}, invalid
				}
			}
		case "rules":
			d.Purpose = "yara"
			d.Environment = ""
			d.Routes = []string{}
		default:
			d.Purpose = "environment"
			if cat == "runtimes" {
				d.Purpose = "runtime"
				if d.Requirements != "" {
					return response{}, invalid
				}
			}
			pins, err := executor.Requirements(d.Requirements)
			if err != nil {
				return response{}, problem{422, "requirements", err.Error()}
			}
			image := executor.Images[d.Python]
			if image == "" {
				return response{}, invalid
			}
			spec.Kind = d.Purpose
			spec.Python = d.Python
			spec.Image = image
			spec.Packages = pins
			d.Source = d.Requirements
			d.Environment = ""
			d.Routes = []string{}
			var locked strings.Builder
			for _, pin := range pins {
				locked.WriteString(pin + "@" + executor.Wheels[pin].SHA256 + "\n")
			}
			key := digest(d.Purpose + image + locked.String())
			buildKey = &key
			if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", key); err != nil {
				return response{}, err
			}
			var old json.RawMessage
			err = tx.QueryRow(ctx, `SELECT jsonb_build_object('id',v.id,'entry_id',v.entry,'operation_id',CASE WHEN o.expires_at>now() THEN o.id END)
 FROM revisions v JOIN library l ON v.entry=l.id JOIN revision_state s ON s.revision=v.id JOIN operations o ON o.revision=v.id
 WHERE v.build_key=$1 AND NOT l.archived AND s.status<>'failed' AND o.kind='build' LIMIT 1`, key).Scan(&old)
			if err == nil {
				return response{202, old}, nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return response{}, err
			}
			status = "queued"
		}
		var err error
		if d.Entry == "" {
			err = tx.QueryRow(ctx, "INSERT INTO library(category,name) VALUES($1,$2) RETURNING id::text", cat, d.Name).Scan(&d.Entry)
		} else {
			err = tx.QueryRow(ctx, "SELECT id::text FROM library WHERE id=$1 AND category=$2 AND name=$3 AND NOT archived FOR UPDATE", d.Entry, cat, d.Name).Scan(&d.Entry)
		}
		if err != nil {
			return response{}, err
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO revisions(entry,version,author,purpose,description,source,checksum,routes,environment,spec,build_key)
 SELECT $1,coalesce(max(version),0)+1,$2,$3,$4,$5,$6,$7,nullif($8,'')::uuid,$9,$10 FROM revisions WHERE entry=$1 RETURNING id::text`,
			d.Entry, p.User.ID, d.Purpose, d.Description, d.Source, digest(d.Source), d.Routes, d.Environment, spec, buildKey).Scan(&id)
		if err != nil {
			return response{}, err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO revision_state(revision,status) VALUES($1,$2)", id, status); err != nil {
			return response{}, err
		}
		if err = logEvent(r, tx, p.User.ID, cat+".version", id); err != nil {
			return response{}, err
		}
		result := map[string]string{"id": id, "entry_id": d.Entry}
		if buildKey != nil {
			op, err := enqueue(ctx, tx, p, r, "build", "admin", id, spec)
			result["operation_id"] = op
			return response{202, result}, err
		}
		return response{201, result}, nil
	}
}

func enqueue(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, kind, role, id string, in executor.Input) (string, error) {
	var op, sample string
	if in.Metadata != nil {
		sample = in.Metadata.SHA256
	}
	raw, err := json.Marshal(in)
	if err != nil || len(raw) > executor.MaxContext {
		return "", problem{413, "context_limit", "Контекст превышает 1 МиБ."}
	}
	err = tx.QueryRow(ctx, `INSERT INTO operations(kind,actor,required_role,revision,sample,request) VALUES($1,$2,$3,nullif($4,'')::uuid,nullif($5,''),$6) RETURNING id::text`, kind, p.User.ID, role, id, sample, raw).Scan(&op)
	if err != nil {
		return "", err
	}
	if err = queue.EnqueueOperation(ctx, tx, op); err != nil {
		return "", err
	}
	return op, logEvent(r, tx, p.User.ID, "runtime."+kind, op)
}

func modify(cat, action string) change {
	return func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
		id := r.PathValue("id")
		var entry, status string
		var published bool
		err := tx.QueryRow(ctx, `SELECT l.id::text,s.status,s.published_at IS NOT NULL FROM revisions v JOIN library l ON l.id=v.entry JOIN revision_state s ON v.id=s.revision
 WHERE v.id=$1 AND l.category=$2 AND NOT l.archived FOR UPDATE OF l,s`, id, cat).Scan(&entry, &status, &published)
		if err != nil {
			return response{}, err
		}
		result := map[string]string{"id": id, "entry_id": entry}
		switch action {
		case "archive":
			_, err = tx.Exec(ctx, "UPDATE library SET archived=true WHERE id=$1", entry)
		case "publish":
			if status != "ready" || published {
				return response{}, conflict
			}
			_, err = tx.Exec(ctx, "UPDATE revision_state SET published_at=now() WHERE revision=$1", id)
		case "validate":
			if published || status == "queued" || status == "checking" {
				return response{}, conflict
			}
			in := executor.Input{Previous: []executor.Previous{}}
			if _, err = resolve(ctx, tx, p, id, &in); err != nil {
				return response{}, err
			}
			if _, err = tx.Exec(ctx, "UPDATE revision_state SET status='queued',error_code='' WHERE revision=$1", id); err != nil {
				return response{}, err
			}
			result["operation_id"], err = enqueue(ctx, tx, p, r, "validate", "editor", id, in)
			return response{202, result}, err
		}
		if err != nil {
			return response{}, err
		}
		return ok(result), logEvent(r, tx, p.User.ID, fmt.Sprintf("%s.%s", cat, action), id)
	}
}
