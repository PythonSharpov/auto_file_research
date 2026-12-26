package graph

import (
	"slices"
	"strings"
)

type Hit struct {
	InstancePath []string `json:"instance_path"`
	NodeID       string   `json:"node_id"`
	AreaID       string   `json:"area_id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Page         int      `json:"page"`
}

// Find counts hits per frozen version once. Even a layered DAG that denotes
// billions of call paths can skip whole empty groups and earlier pages.
func Find(s Snapshot, q string, offset, limit int) []Hit {
	q = strings.ToLower(q)
	contains := func(v string) bool { return strings.Contains(strings.ToLower(v), q) }
	matching := map[string]bool{}
	for id, d := range s.Library {
		matching[id] = contains(id) || contains(d.Name) || contains(d.Source)
	}
	match := func(n Node) bool {
		if contains(n.ID) || contains(n.Name) || contains(n.GroupID) || contains(n.ModuleID) || matching[n.ModuleID] {
			return true
		}
		for _, id := range n.RuleIDs {
			if contains(id) || matching[id] {
				return true
			}
		}
		return false
	}
	type cursor struct {
		key   string
		doc   Document
		idx   int
		pages []int
	}
	seen := map[string]bool{"": true}
	counts := map[string]int{}
	locations := map[string][]int{}
	stack := []cursor{{doc: s.Root}}
	total := offset + limit
	for len(stack) > 0 {
		c := &stack[len(stack)-1]
		if c.idx == len(c.doc.Nodes) {
			hits := 0
			pages := map[string]int{}
			for _, n := range c.doc.Nodes {
				c.pages = append(c.pages, pages[n.AreaID]/25+1)
				pages[n.AreaID]++
				if match(n) {
					hits++
				}
				if n.Kind == "Group" {
					hits += counts[n.GroupID]
				}
				hits = min(hits, total)
			}
			counts[c.key] = hits
			locations[c.key] = c.pages
			stack = stack[:len(stack)-1]
			continue
		}
		n := c.doc.Nodes[c.idx]
		c.idx++
		if d, ok := s.Groups[n.GroupID]; n.Kind == "Group" && ok && !seen[n.GroupID] {
			seen[n.GroupID] = true
			stack = append(stack, cursor{key: n.GroupID, doc: d})
		}
	}
	path := []string{}
	stack = append(stack, cursor{doc: s.Root})
	result := []Hit{}
	for len(stack) > 0 && len(result) < limit {
		c := &stack[len(stack)-1]
		if c.idx == len(c.doc.Nodes) {
			stack = stack[:len(stack)-1]
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			continue
		}
		n := c.doc.Nodes[c.idx]
		c.idx++
		if match(n) {
			if offset > 0 {
				offset--
			} else {
				result = append(result, Hit{slices.Clone(path), n.ID, n.AreaID, n.Name, n.Kind, locations[c.key][c.idx-1]})
			}
		}
		if n.Kind == "Group" {
			if count := counts[n.GroupID]; count <= offset {
				offset -= count
				continue
			}
			path = append(path, n.ID)
			stack = append(stack, cursor{key: n.GroupID, doc: s.Groups[n.GroupID]})
		}
	}
	return result
}
