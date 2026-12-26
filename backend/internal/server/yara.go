package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Draft requests share the same URL with read-only published paths.
// Check the scope before mutate can replay a cached response after demotion.
func (a *API) guardedPath(assemble bool) endpoint {
	handler := a.mutate(yaraPath(assemble))
	return func(w http.ResponseWriter, r *http.Request, p principal) (response, error) {
		if !p.can("editor") && r.Header.Get("Idempotency-Key") != "" {
			data, err := io.ReadAll(io.LimitReader(r.Body, (8<<20)+1))
			var in pathRequest
			if err != nil || len(data) > 8<<20 || !graphDecode(data, &in) {
				return response{}, invalid
			}
			if in.VersionID == "" && in.RunID == "" {
				return response{}, denied
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		return handler(w, r, p)
	}
}

type pathRequest struct {
	GraphID    string      `json:"graph_id"`
	VersionID  string      `json:"version_id"`
	Revision   int         `json:"revision"`
	NodeID     string      `json:"node_id"`
	Instance   []string    `json:"instance_path"`
	Path       []graph.Hop `json:"path"`
	RunID      string      `json:"run_id"`
	Activation string      `json:"activation_id"`
	Cursor     int         `json:"cursor"`
	Limit      int         `json:"limit"`
	Validate   bool        `json:"validate"`
}

func yaraPath(assemble bool) change {
	return func(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
		var in pathRequest
		if !graphDecode(data, &in) || !assemble && in.Validate {
			return response{}, invalid
		}
		if in.Limit == 0 {
			in.Limit = 25
		}
		var result graph.Path
		var err error
		if in.RunID != "" {
			if !validID(in.RunID) || !validID(in.Activation) || in.Path != nil || in.GraphID != "" || in.VersionID != "" || in.Revision != 0 || in.NodeID != "" || in.Instance != nil {
				return response{}, invalid
			}
			result, err = historicalPath(ctx, tx, in)
		} else {
			if in.Activation != "" || in.NodeID == "" {
				return response{}, invalid
			}
			var s graph.Snapshot
			if in.VersionID != "" {
				if !validID(in.VersionID) || in.Revision != 0 || in.GraphID != "" && !validID(in.GraphID) {
					return response{}, invalid
				}
				err = tx.QueryRow(ctx, `SELECT v.snapshot FROM graph_versions v JOIN graph_documents g ON g.id=v.graph_id
    WHERE v.id=$1 AND g.category='graphs' AND ($2='' OR g.id::text=$2)`, in.VersionID, in.GraphID).Scan(&s)
				if err != nil {
					return response{}, err
				}
			} else {
				if !p.can("editor") {
					return response{}, denied
				}
				var out response
				s, out, err = resolveDraft(ctx, tx, r, in.GraphID, in.Revision)
				if err != nil || out.status != 0 {
					return out, err
				}
			}
			result, err = graph.Walk(s, in.NodeID, in.Instance, in.Path, assemble, in.Cursor, in.Limit)
		}
		if err == graph.ErrPath {
			return response{}, problem{422, "invalid_path", "Проверьте выбранные рёбра, вхождение и полноту пути до Start."}
		}
		if err != nil {
			return response{}, err
		}
		if !assemble {
			return ok(result), nil
		}
		return assembleYara(ctx, tx, r, p, result, in.Validate)
	}
}

// Select the actual activation lineage. In particular a Return enters the
// caller through the caller's edge, while a group's local entry has no edge.
func historicalPath(ctx context.Context, tx pgx.Tx, in pathRequest) (graph.Path, error) {
	var s graph.Snapshot
	err := tx.QueryRow(ctx, `SELECT snapshot FROM executions WHERE id=$1 AND NOT preview`, in.RunID).Scan(&s)
	if err != nil {
		return graph.Path{}, err
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE lineage AS (
 SELECT parent_activation_id,node_id,instance_path,in_edge_id,0 AS distance FROM steps
 WHERE run_id=$1 AND activation_id=$2 AND finished_at IS NOT NULL AND status IN ('succeeded','failed')
 AND (kind='End' OR (kind='Action' AND reason='empty_output'))
 UNION ALL
 SELECT a.parent_activation_id,a.node_id,a.instance_path,a.in_edge_id,l.distance+1 FROM lineage l
 JOIN steps a ON a.activation_id=l.parent_activation_id AND a.run_id=$1 WHERE l.distance<10000
 ) SELECT node_id,instance_path,in_edge_id FROM lineage ORDER BY distance`, in.RunID, in.Activation)
	if err != nil {
		return graph.Path{}, err
	}
	defer rows.Close()
	res := graph.Path{Complete: true, Path: []graph.Hop{}, Options: []graph.Choice{}}
	type index struct {
		entry string
		nodes map[string]graph.Node
	}
	cache := map[string]index{"": {nodes: graph.Build(s.Root).Nodes}}
	root := false
	for rows.Next() {
		var id, edge string
		var path []string
		if err := rows.Scan(&id, &path, &edge); err != nil {
			return graph.Path{}, err
		}
		i := cache[""]
		for _, call := range path {
			ver := i.nodes[call].GroupID
			if ver == "" {
				return graph.Path{}, graph.ErrPath
			}
			if _, ok := cache[ver]; !ok {
				d := s.Groups[ver]
				cache[ver] = index{d.EntryID, graph.Build(d).Nodes}
			}
			i = cache[ver]
		}
		n := i.nodes[id]
		if n.Kind == "Start" {
			root = true
			continue
		}
		if len(path) == 0 || id != i.entry {
			res.Path = append(res.Path, graph.Hop{EdgeID: edge, InstancePath: path})
		}
		if n.Kind == "YaraCondition" {
			for _, rule := range n.RuleIDs {
				res.Rules = append(res.Rules, s.Library[rule])
			}
		}
	}
	if err = rows.Err(); err != nil {
		return graph.Path{}, err
	}
	if !root {
		return graph.Path{}, graph.ErrPath
	}
	return res, nil
}

// Names are a hint only. Actual compilation, on request, goes through the
// same isolated validate queue as a single library rule, with no sample.
var declarations = regexp.MustCompile(`(?m)^[ \t]*(?:(?:private|global)\s+)*rule\s+([A-Za-z_][A-Za-z0-9_]*)\b`)

func assembleYara(ctx context.Context, tx pgx.Tx, r *http.Request, p principal, path graph.Path, check bool) (response, error) {
	sources := []string{}
	names := map[string]int{}
	warnings := []string{}
	versions := []map[string]any{}
	total := 0
	for _, d := range path.Rules {
		total += len(d.Source) + 2
		if total > 32<<20 {
			return response{}, problem{413, "export_limit", "Исходный текст больше 32 МиБ."}
		}
		versions = append(versions, map[string]any{"id": d.ID, "name": d.Name, "version": d.Version})
		sources = append(sources, d.Source)
		for _, m := range declarations.FindAllStringSubmatch(d.Source, -1) {
			names[m[1]]++
			if names[m[1]] == 2 {
				warnings = append(warnings, "duplicate_name:"+m[1])
			}
		}
	}
	text := strings.Join(sources, "\n\n")
	result := map[string]any{"text": text, "versions": versions, "path": path.Path, "warnings": warnings, "validation": "unchecked"}
	if len(sources) == 0 {
		result["code"] = "no_rules"
		result["warnings"] = []string{"no_rules"}
		result["validation"] = "no_rules"
	} else if check {
		spec := executor.Input{Kind: "yara", Policy: "ANY", Rules: []executor.Rule{{ID: uuid.NewString(), Source: text}}, Previous: []executor.Previous{}}
		raw, _ := json.Marshal(spec)
		if len(raw) > executor.MaxContext {
			result["validation"] = "unavailable"
		} else {
			op, err := enqueue(ctx, tx, p, r, "validate", p.User.Role, "", spec)
			if err != nil {
				return response{}, err
			}
			result["validation"] = "queued"
			result["operation_id"] = op
		}
	}
	return ok(result), nil
}
