package graph

import (
	"errors"
	"slices"
)

var ErrPath = errors.New("invalid reverse path")

type Hop struct {
	EdgeID       string   `json:"edge_id"`
	InstancePath []string `json:"instance_path"`
}
type Choice struct {
	Hop
	FromID string `json:"from_id"`
	Port   string `json:"port"`
	AreaID string `json:"area_id"`
}
type Path struct {
	Complete bool         `json:"complete"`
	Path     []Hop        `json:"path"`
	Options  []Choice     `json:"options"`
	Next     *int         `json:"next_cursor"`
	Rules    []Dependency `json:"-"`
}

// Walk traverses exactly one reverse path in a validated, acyclic snapshot.
// A call's outer edge picks the return port, never the first inner branch.
// Only concrete edges appear in the protocol, not synthetic call boundaries.
func Walk(s Snapshot, leaf string, instance []string, given []Hop, exact bool, cursor, limit int) (Path, error) {
	result := Path{Path: []Hop{}, Options: []Choice{}, Rules: []Dependency{}}
	failure := func() (Path, error) { return Path{}, ErrPath }
	if limit < 1 || limit > 100 || cursor < 0 {
		return failure()
	}
	type scope struct {
		index Index
		entry string
	}
	cache := map[string]scope{"": {Build(s.Root), ""}}
	path := []string{}
	stack := []scope{cache[""]}
	current := func() scope { return stack[len(stack)-1] }
	enter := func(n Node) bool {
		if n.Kind != "Group" || n.GroupID == "" {
			return false
		}
		child, ok := cache[n.GroupID]
		if !ok {
			d, exists := s.Groups[n.GroupID]
			if !exists {
				return false
			}
			child = scope{Build(d), d.EntryID}
			cache[n.GroupID] = child
		}
		path = append(path, n.ID)
		stack = append(stack, child)
		return true
	}
	for _, call := range instance {
		if !enter(current().index.Nodes[call]) {
			return failure()
		}
	}
	targets := []Node{current().index.Nodes[leaf]}
	if targets[0].Kind != "End" && targets[0].Kind != "Return" {
		return failure()
	}
	// Avoid unbounded expansion when two calls to the same group occur in
	// sequence. Paths longer than a full execution cannot be materialized.
	for len(result.Path) <= DefaultLimits().Activations {
		if len(targets) == 0 {
			return failure()
		}
		if len(targets) == 1 {
			n := targets[0]
			if n.Kind == "Start" {
				if len(stack) != 1 || len(given) != 0 {
					return failure()
				}
				result.Complete = true
				return result, nil
			}
			if n.Kind == "YaraCondition" {
				for _, id := range n.RuleIDs {
					result.Rules = append(result.Rules, s.Library[id])
				}
			}
			if len(stack) > 1 && n.ID == current().entry {
				stack = stack[:len(stack)-1]
				call := path[len(path)-1]
				path = path[:len(path)-1]
				targets = []Node{current().index.Nodes[call]}
				continue
			}
		}
		var candidates []Edge
		for _, n := range targets {
			candidates = append(candidates, current().index.Incoming[n.ID]...)
		}
		if len(candidates) == 0 {
			return failure()
		}
		edge := candidates[0]
		if len(given) > 0 {
			h := given[0]
			given = given[1:]
			if !slices.Equal(h.InstancePath, path) {
				return failure()
			}
			j := slices.IndexFunc(candidates, func(e Edge) bool { return e.ID == h.EdgeID })
			if j < 0 {
				return failure()
			}
			edge = candidates[j]
		} else if exact {
			return failure()
		} else if len(candidates) > 1 {
			if cursor >= len(candidates) {
				return failure()
			}
			stop := min(len(candidates), cursor+min(limit, len(candidates)))
			for _, e := range candidates[cursor:stop] {
				result.Options = append(result.Options, Choice{Hop{e.ID, slices.Clone(path)}, e.FromID, e.Port, current().index.Nodes[e.FromID].AreaID})
			}
			if stop < len(candidates) {
				result.Next = &stop
			}
			return result, nil
		}
		result.Path = append(result.Path, Hop{edge.ID, slices.Clone(path)})
		n := current().index.Nodes[edge.FromID]
		if n.Kind == "Group" {
			if !enter(n) {
				return failure()
			}
			targets = current().index.Returns[edge.Port]
		} else {
			targets = []Node{n}
		}
	}
	return failure()
}
