package server

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/jackc/pgx/v5"
)

const graphCard = `SELECT g.id,g.name,CASE WHEN $2 THEN g.revision ELSE v.revision END revision,
 v.id latest_version_id,(SELECT version_id FROM graph_active) active_version_id
 FROM graph_documents g LEFT JOIN LATERAL
 (SELECT id,revision FROM graph_versions WHERE graph_id=g.id ORDER BY revision DESC LIMIT 1) v ON true
 WHERE g.category=$1 AND ($2 OR v.id IS NOT NULL) `
const graphVersion = `SELECT v.graph_id id,v.id version_id,v.revision,v.author,v.published_at,
 EXISTS(SELECT FROM graph_active WHERE version_id=v.id) active `

func (a *API) graphRead(cat, op string) endpoint {
	return func(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
		ctx := r.Context()
		q := r.URL.Query()
		id := r.PathValue("id")
		version := q.Get("version_id")
		if op == "version" {
			version = r.PathValue("version_id")
		}
		if op != "list" && !validID(id) || version != "" && !validID(version) {
			return response{}, invalid
		}
		n, err := limitFor(r)
		if err != nil {
			return response{}, err
		}
		cur := q.Get("cursor")
		if (op == "list" || op == "versions" || op == "usage") && cur != "" && !validID(cur) {
			return response{}, badCursor
		}
		var data json.RawMessage
		switch op {
		case "list":
			return a.page(ctx, n, graphCard+`AND g.id>coalesce(nullif($3,'')::uuid,'00000000-0000-0000-0000-000000000000')
    AND strpos(lower(g.name),lower($4))>0 ORDER BY g.id LIMIT $5`, "t.id::text", cat, p.can("editor"), cur, q.Get("q"), n+1)
		case "card":
			err = a.pool.QueryRow(ctx, "SELECT to_jsonb(t) FROM ("+graphCard+" AND g.id=$3)t", cat, p.can("editor"), id).Scan(&data)
			return ok(data), err
		case "draft":
			var d graph.Document
			err = a.pool.QueryRow(ctx, "SELECT draft FROM graph_documents WHERE id=$1 AND category=$2", id, cat).Scan(&d)
			return ok(graphDraft(id, d)), err
		case "versions":
			return a.page(ctx, n, graphVersion+` FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id
   WHERE g.id=$1 AND g.category=$2 AND (nullif($3,'') IS NULL OR v.revision<
    (SELECT revision FROM graph_versions WHERE graph_id=g.id AND id=nullif($3,'')::uuid))
   ORDER BY v.revision DESC LIMIT $4`, "t.version_id::text", id, cat, cur, n+1)
		case "version":
			err = a.pool.QueryRow(ctx, `SELECT to_jsonb(t) FROM (`+graphVersion+`,v.snapshot->'root' document,v.snapshot
   FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id WHERE g.id=$1 AND g.category=$2 AND v.id=$3)t`, id, cat, version).Scan(&data)
			return ok(data), err
		case "usage":
			return a.page(ctx, n, graphVersion+` FROM graph_versions v WHERE EXISTS(
     SELECT FROM graph_groups x JOIN graph_versions dep ON dep.id=x.dependency JOIN graph_documents g ON dep.graph_id=g.id
     WHERE x.version_id=v.id AND g.id=$1 AND g.category=$2 AND (nullif($3,'') IS NULL OR dep.id=nullif($3,'')::uuid))
    AND (nullif($4,'') IS NULL OR v.id>nullif($4,'')::uuid) ORDER BY v.id LIMIT $5`, "t.version_id::text", id, cat, version, cur, n+1)
		}
		var s graph.Snapshot
		if version != "" {
			if q.Has("revision") {
				return response{}, invalid
			}
			err = a.pool.QueryRow(ctx, `SELECT snapshot FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id
     WHERE g.id=$1 AND g.category=$2 AND v.id=$3`, id, cat, version).Scan(&s)
		} else {
			if !p.can("editor") {
				return response{}, denied
			}
			rev, e := strconv.Atoi(q.Get("revision"))
			if e != nil {
				return response{}, invalid
			}
			var out response
			err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
				var cause error
				s, out, cause = currentDraft(ctx, tx, r, id, cat, rev)
				return cause
			})
			if out.status != 0 {
				return out, err
			}
		}
		if err != nil {
			return response{}, err
		}
		if op == "dependencies" {
			return ok(map[string]any{"groups": slices.Sorted(maps.Keys(s.Groups)), "library": slices.Sorted(maps.Keys(s.Library)), "revision": s.Root.Revision}), nil
		}
		offset := 0
		if cur != "" {
			offset, err = strconv.Atoi(cur)
			if err != nil || offset < 0 || offset > 1<<30 {
				return response{}, badCursor
			}
		}
		result := map[string]any{"revision": s.Root.Revision, "next_cursor": nil}
		if op == "find" {
			items := graph.Find(s, q.Get("q"), offset, n+1)
			if len(items) > n {
				result["next_cursor"] = strconv.Itoa(offset + n)
				items = items[:n]
			}
			result["items"] = items
		} else {
			var path []string
			if q.Has("instance_path") && json.Unmarshal([]byte(q.Get("instance_path")), &path) != nil {
				return response{}, invalid
			}
			d, okDoc := graph.Lookup(s, path)
			if !okDoc {
				return response{}, missing
			}
			i := graph.Build(d)
			counts := map[string]int{}
			items := []any{}
			pos := 0
			for _, node := range d.Nodes {
				if q.Has("area_id") && node.AreaID != q.Get("area_id") {
					continue
				}
				counts[node.Kind]++
				pos++
				if pos <= offset {
					continue
				}
				if len(items) == n {
					result["next_cursor"] = strconv.Itoa(offset + n)
					continue
				}
				items = append(items, map[string]any{"node": node, "incoming": append([]graph.Edge{}, i.Incoming[node.ID]...), "outgoing": append([]graph.Edge{}, i.Outgoing[node.ID]...)})
			}
			result["counts"] = counts
			result["items"] = items
		}
		return ok(result), nil
	}
}
