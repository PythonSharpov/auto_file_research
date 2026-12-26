package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (a *API) graphRoutes(add func(string, string, string, bool, endpoint)) {
	for _, cat := range []string{"graphs", "groups"} {
		path := prefix + "/" + cat
		add("POST", path, "editor", false, a.mutate(saveGraph(cat, true)))
		add("GET", path, "viewer", false, a.graphRead(cat, "list"))
		path += "/{id}"
		add("GET", path, "viewer", false, a.graphRead(cat, "card"))
		add("GET", path+"/draft", "editor", false, a.graphRead(cat, "draft"))
		add("PUT", path+"/draft", "editor", false, a.mutate(saveGraph(cat, false)))
		for _, op := range []string{"versions", "dependencies", "usage", "children", "find"} {
			add("GET", path+"/"+op, "viewer", false, a.graphRead(cat, op))
		}
		add("GET", path+"/versions/{version_id}", "viewer", false, a.graphRead(cat, "version"))
		add("POST", path+"/validate", "editor", false, a.mutate(checkGraph(cat, false)))
		add("POST", path+"/publish", "admin", false, a.mutate(checkGraph(cat, true)))
	}
	add("POST", prefix+"/graphs/{id}/versions/{version_id}/activate", "admin", false, a.mutate(activateGraph))
	add("POST", prefix+"/yara/paths", "viewer", false, a.guardedPath(false))
	add("POST", prefix+"/yara/assemble", "viewer", false, a.guardedPath(true))
	add("GET", prefix+"/yara/checks/{id}", "viewer", false, a.operation)
}

func graphDecode(data []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func graphProblem(r *http.Request, status int, code, message string, details any) response {
	return response{status, map[string]any{"code": code, "message": message, "details": details, "request_id": r.Header.Get("X-Request-ID")}}
}
func stale(r *http.Request, revision int) response {
	return graphProblem(r, 409, "stale_revision", "Черновик уже изменён. Сохраните локальную копию или загрузите новую ревизию.", map[string]int{"revision": revision})
}
func graphDraft(id string, d graph.Document) map[string]any {
	return map[string]any{"id": id, "revision": d.Revision, "document": d}
}

func saveGraph(cat string, create bool) change {
	return func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
		var in struct {
			Name     string          `json:"name"`
			Revision int             `json:"revision"`
			Document *graph.Document `json:"document"`
			From     string          `json:"from_version_id"`
		}
		if !graphDecode(data, &in) || in.From != "" && (in.Document != nil || !validID(in.From)) {
			return response{}, invalid
		}
		id := r.PathValue("id")
		if create {
			in.Name = strings.TrimSpace(in.Name)
			if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || in.Revision != 0 {
				return response{}, invalid
			}
			id = uuid.NewString()
		} else {
			if in.Document == nil && in.From == "" || in.Name != "" {
				return response{}, invalid
			}
			var current int
			if err := tx.QueryRow(ctx, "SELECT revision FROM graph_documents WHERE id=$1 AND category=$2 FOR UPDATE", id, cat).Scan(&current); err != nil {
				return response{}, err
			}
			if current != in.Revision {
				return stale(r, current), nil
			}
		}
		d := graph.Document{}
		if in.From != "" {
			if err := tx.QueryRow(ctx, `SELECT snapshot->'root' FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id WHERE v.id=$1 AND g.category=$2`, in.From, cat).Scan(&d); err != nil {
				return response{}, err
			}
		} else if in.Document != nil {
			d = *in.Document
		}
		if d.SchemaVersion != "" && d.SchemaVersion != graph.Schema {
			return response{}, invalid
		}
		d.SchemaVersion = graph.Schema
		d.GraphID = id
		d.Revision = in.Revision + 1
		if d.Starts == nil {
			d.Starts = []graph.Start{}
		}
		if d.Nodes == nil {
			d.Nodes = []graph.Node{}
		}
		if d.Edges == nil {
			d.Edges = []graph.Edge{}
		}
		if d.Areas == nil {
			d.Areas = []graph.Area{}
		}
		if d.OrderedSets == nil {
			d.OrderedSets = []graph.OrderedSet{}
		}
		status := 200
		var err error
		if create {
			status = 201
			_, err = tx.Exec(ctx, `INSERT INTO graph_documents(id,category,name,author,revision,draft) VALUES ($1,$2,$3,$4,1,$5)`, id, cat, in.Name, p.User.ID, d)
		} else {
			_, err = tx.Exec(ctx, `UPDATE graph_documents SET revision=$2,draft=$3,updated_at=clock_timestamp() WHERE id=$1`, id, d.Revision, d)
		}
		if err != nil {
			return response{}, err
		}
		return response{status, graphDraft(id, d)}, logEvent(r, tx, p.User.ID, cat+".draft", id)
	}
}

// Each direct group embeds a frozen flat closure. Merging maps reuses its
// transitive snapshots even when the underlying library is later archived.
func freezeGraph(ctx context.Context, tx pgx.Tx, d graph.Document) (graph.Snapshot, error) {
	s := graph.Snapshot{Root: d, Groups: map[string]graph.Document{}, Library: map[string]graph.Dependency{}, Limits: graph.DefaultLimits()}
	groups, refs := map[string]bool{}, map[string]bool{}
	for _, n := range d.Nodes {
		switch n.Kind {
		case "Group":
			if validID(n.GroupID) {
				groups[n.GroupID] = true
			}
		case "Action", "PythonCondition":
			if validID(n.ModuleID) {
				refs[n.ModuleID] = true
			}
		case "YaraCondition":
			for _, id := range n.RuleIDs {
				if validID(id) {
					refs[id] = true
				}
			}
		}
	}
	if len(groups) > 0 {
		rows, err := tx.Query(ctx, `SELECT v.id::text, v.snapshot FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id
   WHERE g.category='groups' AND v.id=ANY($1::uuid[])`, slices.Collect(maps.Keys(groups)))
		if err != nil {
			return s, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var sub graph.Snapshot
			if err = rows.Scan(&id, &sub); err != nil {
				return s, err
			}
			s.Groups[id] = sub.Root
			maps.Copy(s.Groups, sub.Groups)
			maps.Copy(s.Library, sub.Library)
		}
		if err = rows.Err(); err != nil {
			return s, err
		}
	}
	if len(refs) == 0 {
		return s, nil
	}
	rows, err := tx.Query(ctx, `SELECT r.id::text,r.entry::text,l.name,r.version,r.purpose,r.source,r.routes,
 coalesce(r.environment::text,''),coalesce(e.manifest->>'image','')
 FROM revisions r JOIN library l ON l.id=r.entry JOIN revision_state rs ON rs.revision=r.id
 LEFT JOIN revision_state e ON e.revision=r.environment AND e.status='ready'
 WHERE r.id=ANY($1::uuid[]) AND rs.published_at IS NOT NULL AND rs.status='ready'
 AND l.category IN ('rules','modules') AND NOT l.archived FOR SHARE OF l,rs`, slices.Collect(maps.Keys(refs)))
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var dep graph.Dependency
		if err = rows.Scan(&dep.ID, &dep.EntryID, &dep.Name, &dep.Version, &dep.Purpose, &dep.Source, &dep.Routes, &dep.Environment, &dep.Image); err != nil {
			return s, err
		}
		s.Library[dep.ID] = dep
	}
	return s, rows.Err()
}

func currentDraft(ctx context.Context, tx pgx.Tx, r *http.Request, id, cat string, revision int) (graph.Snapshot, response, error) {
	var d graph.Document
	if !validID(id) {
		return graph.Snapshot{}, response{}, invalid
	}
	err := tx.QueryRow(ctx, `SELECT draft FROM graph_documents WHERE id=$1 AND category=$2 FOR SHARE`, id, cat).Scan(&d)
	if err != nil {
		return graph.Snapshot{}, response{}, err
	}
	if revision != d.Revision {
		return graph.Snapshot{}, stale(r, d.Revision), nil
	}
	s, err := freezeGraph(ctx, tx, d)
	return s, response{}, err
}
func invalidGraph(r *http.Request, issues []graph.Issue) response {
	return graphProblem(r, 422, "invalid_graph", "Исправьте ошибки схемы.", map[string]any{"issues": issues})
}
func resolveDraft(ctx context.Context, tx pgx.Tx, r *http.Request, id string, revision int) (graph.Snapshot, response, error) {
	s, out, err := currentDraft(ctx, tx, r, id, "graphs", revision)
	if err == nil && out.status == 0 {
		if issues := graph.Validate(s, false); len(issues) > 0 {
			out = invalidGraph(r, issues)
		}
	}
	return s, out, err
}

func checkGraph(cat string, publish bool) change {
	return func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
		var in struct {
			Revision   int  `json:"revision"`
			GroupDepth *int `json:"group_depth"`
		}
		if !graphDecode(data, &in) || in.GroupDepth != nil && (!publish || *in.GroupDepth < 1 || *in.GroupDepth > 256) {
			return response{}, invalid
		}
		id := r.PathValue("id")
		s, out, err := currentDraft(ctx, tx, r, id, cat, in.Revision)
		if err != nil || out.status != 0 {
			return out, err
		}
		issues := graph.Validate(s, cat == "groups")
		if !publish {
			return ok(map[string]any{"valid": len(issues) == 0, "issues": issues, "revision": in.Revision}), nil
		}
		if len(issues) > 0 {
			return invalidGraph(r, issues), nil
		}
		if in.GroupDepth != nil {
			s.Limits.GroupDepth = *in.GroupDepth
		}
		var v string
		err = tx.QueryRow(ctx, `INSERT INTO graph_versions(graph_id,revision,snapshot,author)
 VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING RETURNING id::text`, id, in.Revision, s, p.User.ID).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return response{}, conflict
		}
		if err != nil {
			return response{}, err
		}
		if len(s.Groups) > 0 {
			if _, err = tx.Exec(ctx, "INSERT INTO graph_groups SELECT $1,unnest($2::uuid[])", v, slices.Collect(maps.Keys(s.Groups))); err != nil {
				return response{}, err
			}
		}
		if len(s.Library) > 0 {
			if _, err = tx.Exec(ctx, "INSERT INTO graph_library SELECT $1,unnest($2::uuid[])", v, slices.Collect(maps.Keys(s.Library))); err != nil {
				return response{}, err
			}
		}
		return response{201, map[string]any{"id": id, "version_id": v, "revision": in.Revision}}, logEvent(r, tx, p.User.ID, cat+".publish", v)
	}
}

func activateGraph(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
	var in struct {
		Expected *string `json:"expected_version_id"`
	}
	v := r.PathValue("version_id")
	if !graphDecode(data, &in) || in.Expected == nil || !validID(v) {
		return response{}, invalid
	}
	// Serialize first activation as well as replacements. No intermediate
	// "inactive" row is visible to an upload or replay.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('afr:activate'),hashtext(current_schema()))"); err != nil {
		return response{}, err
	}
	var old string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT version_id::text FROM graph_active),'') FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id
 WHERE v.id=$1 AND g.id=$2 AND g.category='graphs'`, v, r.PathValue("id")).Scan(&old)
	if err != nil {
		return response{}, err
	}
	if old != *in.Expected {
		return graphProblem(r, 409, "stale_version", "Активная версия изменилась.", map[string]string{"version_id": old}), nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO graph_active(version_id,actor) VALUES($1,$2)
 ON CONFLICT(singleton) DO UPDATE SET version_id=excluded.version_id,actor=excluded.actor,activated_at=excluded.activated_at`, v, p.User.ID)
	if err != nil {
		return response{}, err
	}
	return ok(map[string]string{"version_id": v}), logEvent(r, tx, p.User.ID, "graphs.activate", v)
}
