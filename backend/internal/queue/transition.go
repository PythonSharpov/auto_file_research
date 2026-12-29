package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
	"github.com/jackc/pgx/v5"
)

func (x *execution) condition(n graph.Node, raw json.RawMessage) (string, json.RawMessage) {
	if n.Kind == "PythonCondition" {
		var r struct {
			Route string
			Value json.RawMessage
		}
		if json.Unmarshal(raw, &r) == nil {
			route, err := executor.Condition(r.Value, x.Library[n.ModuleID].Routes)
			if err == nil && route == r.Route {
				return route, raw
			}
		}
		return "", nil
	}
	var r struct {
		Policy, Route string
		Matches       []struct {
			ID    string
			Rules []string
		}
	}
	if json.Unmarshal(raw, &r) != nil || n.Policy != r.Policy || r.Matches == nil {
		return "", nil
	}
	matches := []map[string]any{}
	pos := 0
	for _, m := range r.Matches {
		i := slices.Index(n.RuleIDs[pos:], m.ID)
		if i < 0 || len(m.Rules) == 0 {
			return "", nil
		}
		pos += i + 1
		dep := x.Library[m.ID]
		matches = append(matches, map[string]any{"id": m.ID, "name": dep.Name, "version": dep.Version, "rules": m.Rules})
	}
	route := "Default"
	if len(matches) == len(n.RuleIDs) || n.Policy == "ANY" && len(matches) > 0 {
		route = "Match"
	}
	if route != r.Route {
		return "", nil
	}
	data, _ := json.Marshal(map[string]any{"matches": matches, "route": route, "policy": n.Policy})
	return route, data
}

type emission struct {
	artifact string
	ordinal  int
}

// Charge the entire verified manifest under the execution lock BEFORE
// inserting any child reference, including non-emitting nested archives.
func (x *execution) artifacts(ctx context.Context, tx pgx.Tx, a activation, b executor.VerifiedBatch) ([]emission, string, error) {
	if b.Schema != "ArtifactBatch/v1" || !executor.ValidValue(b.Result.Kind, b.Result.Value) || b.Items == nil {
		return nil, "invalid_result", nil
	}
	if b.Mode == "keep" && len(b.Items) == 0 {
		return []emission{{a.artifact, 0}}, "", nil
	}
	if b.Mode != "replace" {
		return nil, "invalid_result", nil
	}
	var depth int
	if err := tx.QueryRow(ctx, "SELECT depth FROM artifacts WHERE artifact_id=$1", a.artifact).Scan(&depth); err != nil {
		return nil, "", err
	}
	levels := map[string]int{"": depth}
	size := x.bytes
	for i, it := range b.Items {
		parent, ok := levels[it.Parent]
		if !ok || it.Ordinal != i || it.Slot != fmt.Sprintf("part%d", i) || it.Depth != parent+1 || it.Size < 0 {
			return nil, "invalid_result", nil
		}
		if it.Depth > x.Limits.Depth || it.Size > x.Limits.Bytes-size || x.children+len(b.Items) > x.Limits.Items {
			return nil, "budget_limit", nil
		}
		levels[it.Slot] = it.Depth
		size += it.Size
	}
	x.bytes = size
	x.children += len(b.Items)
	slots := map[string]string{"": a.artifact}
	var emitted []emission
	for _, it := range b.Items {
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO artifacts(run_id,parent_artifact_id,producer_activation_id,ordinal,depth,label,emit,
   sha256,sha1,md5,size,format,header) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING artifact_id::text`,
			x.id, slots[it.Parent], a.id, it.Ordinal, it.Depth, it.Label, it.Emit, it.SHA256, it.SHA1, it.MD5, it.Size, it.Format, it.Header).Scan(&id)
		if err != nil {
			return nil, "", err
		}
		slots[it.Slot] = id
		if it.Emit {
			emitted = append(emitted, emission{id, it.Ordinal})
		}
	}
	return emitted, "", nil
}

func (x *execution) complete(ctx context.Context, tx pgx.Tx, c Claim, a activation, out executor.Output) error {
	scope := x.scope(a.path)
	n := scope.Nodes[a.node]
	if n.ID == "" {
		return abortRun(ctx, tx, x.id, "invalid_snapshot")
	}
	port, reason, status := "Next", "", "succeeded"
	code := out.Error
	fan := []emission{{a.artifact, 0}}
	var next []target
	var entry json.RawMessage
	var err error
	if code == "" {
		switch n.Kind {
		case "Start", "Merge", "Jump":
		case "End":
			port, reason = "", n.Reason
			if n.Outcome == "failure" {
				x.code = "end_failure"
				status = "failed"
			}
		case "Group":
			port = "Enter"
			d := x.Groups[n.GroupID]
			next = append(next, target{node: d.EntryID, path: append(slices.Clone(a.path), n.ID), artifact: a.artifact})
		case "Return":
			if len(a.path) == 0 {
				return abortRun(ctx, tx, x.id, "invalid_return")
			}
			port = n.Port
		case "PythonCondition", "YaraCondition":
			port, out.Payload = x.condition(n, out.Payload)
			if port == "" {
				code = "invalid_result"
			}
		case "Action":
			var b executor.VerifiedBatch
			if json.Unmarshal(out.Payload, &b) != nil {
				code = "invalid_result"
				break
			}
			fan, code, err = x.artifacts(ctx, tx, a, b)
			if err != nil {
				return err
			}
			if code != "" {
				break
			}
			if len(fan) == 0 {
				port = ""
				reason = "empty_output"
			}
			_, err = tx.Exec(ctx, `INSERT INTO action_results(activation_id,run_id,seq,node_id,artifact_id,module_id,module_version,module_name,kind,value)
    SELECT activation_id,run_id,seq,node_id,artifact_id,module_id,module_version,module_name,$2,$3 FROM steps WHERE activation_id=$1`,
				a.id, b.Result.Kind, b.Result.Value)
			if err != nil {
				return err
			}
			ver := x.Library[n.ModuleID].Version
			if ver == 0 {
				ver = 1
			}
			entry, err = json.Marshal(executor.Previous{ActivationID: a.id, ArtifactID: a.artifact, NodeID: a.node, InstancePath: a.path, ModuleID: n.ModuleID, ModuleVersion: ver, Kind: b.Result.Kind, Value: b.Result.Value})
			if err != nil {
				return err
			}
		default:
			return abortRun(ctx, tx, x.id, "invalid_snapshot")
		}
	}
	if code == "budget_limit" {
		return abortRun(ctx, tx, x.id, code)
	}
	if code != "" {
		port, status, out.Payload = "Error", "failed", nil
		x.warnings++
		fan = []emission{{a.artifact, 0}}
	}
	if n.Kind == "PythonCondition" || n.Kind == "YaraCondition" {
		entry, err = json.Marshal(map[string]any{"activation_id": a.id, "node_id": a.node, "instance_path": a.path,
			"artifact_id": a.artifact, "port": port, "output": out.Payload, "error_code": code})
		if err != nil {
			return err
		}
	}
	if n.Kind != "Group" && port != "" {
		from, path := n.ID, a.path
		if n.Kind == "Return" {
			from, path = path[len(path)-1], path[:len(path)-1]
			scope = x.scope(path)
		}
		var edge graph.Edge
		for _, e := range scope.Outgoing[from] {
			if e.Port == port {
				edge = e
				break
			}
		}
		if edge.ID == "" {
			return abortRun(ctx, tx, x.id, "invalid_target")
		}
		for _, f := range fan {
			next = append(next, target{node: edge.ToID, edge: edge.ID, artifact: f.artifact, path: path, ordinal: f.ordinal})
		}
	}
	if len(entry) > 0 {
		a.used += len(entry) + 1
		a.head = a.id
	}
	_, err = tx.Exec(ctx, `UPDATE steps SET port=$2,status=$3,reason=$4,error_code=$5,output=$6,context_entry=$7,
  finished_at=clock_timestamp() WHERE activation_id=$1`, a.id, port, status, reason, code, out.Payload, entry)
	if err != nil {
		return err
	}
	if !x.preview {
		if err = search.IndexStep(ctx, tx, a.id, n.Name); err != nil {
			return err
		}
	}
	if err = ack(ctx, tx, c); err != nil {
		return err
	}
	return x.schedule(ctx, tx, a, next)
}
