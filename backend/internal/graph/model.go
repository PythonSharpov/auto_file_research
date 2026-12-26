// Package graph defines flat, versioned documents. Calls use local node IDs.
// A snapshot holds each transitive dependency once, irrespective of how
// often a group is instantiated.
package graph

import "encoding/json"

const Schema = "Graph/v1"

type Document struct {
	SchemaVersion string       `json:"schema_version"`
	GraphID       string       `json:"graph_id"`
	Revision      int          `json:"revision"`
	Starts        []Start      `json:"starts"`
	EntryID       string       `json:"entry_id,omitempty"`
	Outputs       []string     `json:"outputs,omitempty"`
	Nodes         []Node       `json:"nodes"`
	Edges         []Edge       `json:"edges"`
	Areas         []Area       `json:"areas"`
	OrderedSets   []OrderedSet `json:"ordered_sets"`
}
type Node struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Name     string          `json:"name,omitempty"`
	ModuleID string          `json:"module_id,omitempty"`
	RuleIDs  []string        `json:"rule_ids,omitempty"`
	GroupID  string          `json:"group_id,omitempty"`
	Policy   string          `json:"policy,omitempty"`
	Port     string          `json:"port,omitempty"`
	Outcome  string          `json:"outcome,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	Params   json.RawMessage `json:"params,omitempty"`
	AreaID   string          `json:"area_id,omitempty"`
	X        float64         `json:"x"`
	Y        float64         `json:"y"`
}
type Start struct {
	ID     string `json:"id"`
	Active bool   `json:"active"`
}
type Edge struct {
	ID     string `json:"id"`
	FromID string `json:"from_id"`
	Port   string `json:"port"`
	ToID   string `json:"to_id"`
}
type Area struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}
type OrderedSet struct {
	ID         string   `json:"id"`
	FromID     string   `json:"from_id"`
	Port       string   `json:"port"`
	Conditions []string `json:"conditions"`
	FallbackID string   `json:"fallback_id"`
}
type Dependency struct {
	ID          string   `json:"id"`
	EntryID     string   `json:"entry_id"`
	Name        string   `json:"name"`
	Version     int      `json:"version"`
	Purpose     string   `json:"purpose"`
	Source      string   `json:"source"`
	Environment string   `json:"environment,omitempty"`
	Image       string   `json:"image,omitempty"`
	Routes      []string `json:"routes"`
}
type Limits struct {
	GroupDepth   int   `json:"group_depth"`
	Activations  int   `json:"activations"`
	Seconds      int   `json:"seconds"`
	ContextBytes int   `json:"context_bytes"`
	Depth        int   `json:"depth"`
	Items        int   `json:"items"`
	Bytes        int64 `json:"bytes"`
}

func DefaultLimits() Limits {
	return Limits{GroupDepth: 64, Activations: 10000, Seconds: 300, ContextBytes: 2 << 20, Depth: 5, Items: 100, Bytes: 64 << 20}
}

type Snapshot struct {
	Root    Document              `json:"root"`
	Groups  map[string]Document   `json:"groups"`
	Library map[string]Dependency `json:"library"`
	Limits  Limits                `json:"limits"`
}

type Index struct {
	Nodes    map[string]Node
	Incoming map[string][]Edge
	Outgoing map[string][]Edge
	Returns  map[string][]Node
	Counts   map[string]int
}

func Build(d Document) Index {
	i := Index{Nodes: map[string]Node{}, Incoming: map[string][]Edge{}, Outgoing: map[string][]Edge{}, Returns: map[string][]Node{}, Counts: map[string]int{}}
	for _, n := range d.Nodes {
		i.Nodes[n.ID] = n
		i.Counts[n.Kind]++
		if n.Kind == "Return" {
			i.Returns[n.Port] = append(i.Returns[n.Port], n)
		}
	}
	for _, e := range d.Edges {
		i.Incoming[e.ToID] = append(i.Incoming[e.ToID], e)
		i.Outgoing[e.FromID] = append(i.Outgoing[e.FromID], e)
	}
	return i
}

func Lookup(s Snapshot, path []string) (Document, bool) {
	d := s.Root
	for _, id := range path {
		found := false
		for _, n := range d.Nodes {
			if n.ID == id && n.Kind == "Group" {
				d, found = s.Groups[n.GroupID]
				break
			}
		}
		if !found {
			return Document{}, false
		}
	}
	return d, true
}
