package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (a *API) historyRoutes(add func(string, string, string, bool, endpoint)) {
	add("POST", prefix+"/previews", "editor", false, a.mutate(preview))
	add("GET", prefix+"/previews/{id}", "editor", false, a.tracePage(true, false))
	add("GET", prefix+"/runs/{run_id}/steps", "viewer", false, a.tracePage(false, false))
	add("GET", prefix+"/runs/{run_id}/results", "viewer", false, a.tracePage(false, true))
	add("GET", prefix+"/runs/{run_id}/steps/{activation_id}", "viewer", false, a.stepDetail)
}

func preview(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
	var in struct {
		GraphID  string `json:"graph_id"`
		Revision int    `json:"revision"`
		SHA      string `json:"sha256"`
	}
	if executor.Decode(data, &in) != nil || !validID(in.GraphID) || !hashRE.MatchString(in.SHA) {
		return response{}, invalid
	}
	s, out, err := resolveDraft(ctx, tx, r, in.GraphID, in.Revision)
	if err != nil || out.status != 0 {
		return out, err
	}
	id := uuid.NewString()
	tag, err := tx.Exec(ctx, `WITH x AS (
  INSERT INTO executions(id,preview,actor,sha256,version,snapshot)
  SELECT $1,true,$2,sha256,$3,$4 FROM files WHERE sha256=$5 RETURNING id)
  INSERT INTO jobs(kind,task_key,execution_id,attempt) SELECT 'preview',id::text,id,0 FROM x`,
		id, p.User.ID, "draft:"+in.GraphID+":"+strconv.Itoa(in.Revision), s, in.SHA)
	if err != nil {
		return response{}, err
	}
	if tag.RowsAffected() != 1 {
		return response{}, missing
	}
	return response{202, map[string]string{"id": id}}, logEvent(r, tx, p.User.ID, "graphs.preview", id)
}

// Do not expose dispatch bindings, private context links or attempts. The
// preview namespace has no entry in runs and requires both role and ownership.
const stepJSON = `(to_jsonb(s)-'context_entry'-'context_head'-'context_bytes')||jsonb_build_object('sha256',a.sha256)`

func (a *API) tracePage(isPreview, results bool) endpoint {
	return func(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
		id := r.PathValue("run_id")
		if isPreview {
			id = r.PathValue("id")
		}
		q := r.URL.Query()
		n, err := limitFor(r)
		if !validID(id) || err != nil || q.Has("artifact_id") && !validID(q.Get("artifact_id")) {
			return response{}, invalid
		}
		cursor := 0
		if q.Has("cursor") {
			cursor, err = strconv.Atoi(q.Get("cursor"))
			if err != nil || cursor <= 0 || cursor > 10000 {
				return response{}, badCursor
			}
		}
		ctx := r.Context()
		var state, code, version, graphID string
		err = a.pool.QueryRow(ctx, `SELECT status,error_code,version,snapshot->'root'->>'graph_id'
   FROM executions WHERE id=$1 AND preview=$2 AND (NOT preview OR actor=$3 OR $4)`,
			id, isPreview, p.User.ID, p.can("admin")).Scan(&state, &code, &version, &graphID)
		if err != nil {
			return response{}, err
		}
		query := `SELECT s.seq,` + stepJSON + `,to_jsonb(v) FROM steps s JOIN artifacts a USING(artifact_id)
   LEFT JOIN action_results v USING(activation_id)`
		if results {
			query = `SELECT s.seq,to_jsonb(v),NULL::jsonb FROM steps s JOIN action_results v USING(activation_id)`
		}
		rows, err := a.pool.Query(ctx, query+` WHERE s.run_id=$1 AND s.seq>$2 AND ($3='' OR s.start_id=$3)
   AND ($4='' OR s.artifact_id=NULLIF($4,'')::uuid) ORDER BY s.seq LIMIT $5`, id, cursor, q.Get("start_id"), q.Get("artifact_id"), n+1)
		if err != nil {
			return response{}, err
		}
		defer rows.Close()
		var next *string
		items, values := []json.RawMessage{}, []json.RawMessage{}
		for rows.Next() {
			if len(items) == n {
				s := strconv.Itoa(cursor)
				next = &s
				break
			}
			var row, value json.RawMessage
			if err = rows.Scan(&cursor, &row, &value); err != nil {
				return response{}, err
			}
			items = append(items, row)
			if value != nil {
				values = append(values, value)
			}
		}
		data := map[string]any{"version": version, "graph_id": graphID, "preview": isPreview, "next_cursor": next, "items": items}
		if isPreview {
			data["id"] = id
			data["status"] = state
			data["error_code"] = code
			data["results"] = values
		}
		return ok(data), rows.Err()
	}
}

func (a *API) stepDetail(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	id, step := r.PathValue("run_id"), r.PathValue("activation_id")
	if !validID(id) || !validID(step) {
		return response{}, invalid
	}
	var data json.RawMessage
	err := a.pool.QueryRow(r.Context(), `SELECT jsonb_build_object('step',`+stepJSON+`,'snapshot',x.snapshot,
 'artifacts',(SELECT jsonb_agg(b ORDER BY b.depth,b.ordinal) FROM artifacts b
 WHERE b.artifact_id=s.artifact_id OR b.producer_activation_id=s.activation_id))
 FROM steps s JOIN executions x ON x.id=s.run_id JOIN artifacts a ON a.artifact_id=s.artifact_id
 WHERE x.id=$1 AND NOT x.preview AND s.activation_id=$2`, id, step).Scan(&data)
	return ok(data), err
}
