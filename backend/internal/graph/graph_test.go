package graph

import (
	"fmt"
	"slices"
	"testing"
)

func baseline() Snapshot {
	return Snapshot{Root: Document{SchemaVersion: Schema, Starts: []Start{{"s", true}},
		Nodes: []Node{{ID: "s", Kind: "Start"}, {ID: "j", Kind: "Jump"}, {ID: "e", Kind: "End", Outcome: "success"}},
		Edges: []Edge{{"a", "s", "Next", "j"}, {"b", "j", "Next", "e"}}}, Groups: map[string]Document{}, Library: map[string]Dependency{}}
}
func issue(t *testing.T, s Snapshot, code string) {
	t.Helper()
	issues := Validate(s, false)
	for _, v := range issues {
		if v.Code == code {
			return
		}
	}
	t.Fatalf("expected %q in %+v", code, issues)
}

func TestGraphValidation(t *testing.T) {
	if issues := Validate(baseline(), false); len(issues) > 0 {
		t.Fatal(issues)
	}
	for code, mutate := range map[string]func(*Document){
		"cycle":           func(d *Document) { d.Edges[1].ToID = "j" },
		"unknown_port":    func(d *Document) { d.Edges[1].Port = "Default" },
		"no_active_start": func(d *Document) { d.Starts[0].Active = false },
		"missing_target":  func(d *Document) { d.Edges[1].ToID = "outside" },
		"merge_inputs":    func(d *Document) { d.Nodes[1].Kind = "Merge" },
		"invalid_module":  func(d *Document) { d.Nodes[1].Kind = "PythonCondition" },
		"invalid_return":  func(d *Document) { d.Nodes[2].Kind = "Return" },
		"unreachable":     func(d *Document) { d.Edges[0].ToID = "e" },
		"unconnected":     func(d *Document) { d.Edges = d.Edges[1:] },
		"duplicate_port":  func(d *Document) { d.Edges = append(d.Edges, Edge{"dup", "s", "Next", "e"}) },
	} {
		s := baseline()
		mutate(&s.Root)
		issue(t, s, code)
	}
}
func TestDeepGraphsAndMemoizedFind(t *testing.T) {
	s := baseline()
	for i := range 16000 {
		id := fmt.Sprint(i)
		prev := s.Root.Edges[len(s.Root.Edges)-1].ToID
		s.Root.Edges[len(s.Root.Edges)-1].ToID = id
		s.Root.Edges = append(s.Root.Edges, Edge{id, id, "Next", prev})
		s.Root.Nodes = append(s.Root.Nodes, Node{ID: id, Kind: "Jump"})
	}
	if issues := Validate(s, false); len(issues) != 0 {
		t.Fatal(issues)
	}
	s = baseline()
	s.Root.Nodes[1] = Node{ID: "j", Kind: "Group", GroupID: "0"}
	s.Root.Edges[1].Port = "out"
	for i := range 257 {
		d := Document{SchemaVersion: Schema, EntryID: "first", Outputs: []string{"out"},
			Nodes: []Node{{ID: "first", Kind: "Group", GroupID: fmt.Sprint(i + 1)}, {ID: "second", Kind: "Group", GroupID: fmt.Sprint(i + 1)}, {ID: "return", Kind: "Return", Port: "out"}},
			Edges: []Edge{{"a", "first", "out", "second"}, {"b", "second", "out", "return"}}}
		s.Groups[fmt.Sprint(i)] = d
	}
	s.Groups["257"] = Document{SchemaVersion: Schema, EntryID: "return", Outputs: []string{"out"}, Nodes: []Node{{ID: "return", Kind: "Return", Port: "out", Name: "needle"}}}
	if issues := Validate(s, false); len(issues) != 0 {
		t.Fatal(issues)
	}
	if hits := Find(s, "absent", 0, 10); len(hits) != 0 {
		t.Fatal(hits)
	}
	if hits := Find(s, "needle", 1000000, 2); len(hits) != 2 || len(hits[0].InstancePath) != 258 || slices.Equal(hits[0].InstancePath, hits[1].InstancePath) {
		t.Fatal(hits)
	}
	s.Groups["257"] = s.Groups["0"]
	issue(t, s, "group_cycle")
}

func TestWalkReturnsAndEdges(t *testing.T) {
	s := baseline()
	s.Root.Nodes[1] = Node{ID: "j", Kind: "Group", GroupID: "v"}
	s.Root.Edges[1].Port = "exit"
	s.Library["r"] = Dependency{ID: "r", Purpose: "yara", Source: "rule a { condition: true }"}
	s.Groups["v"] = Document{SchemaVersion: Schema, EntryID: "inside", Outputs: []string{"exit"},
		Nodes: []Node{{ID: "inside", Kind: "YaraCondition", Policy: "ANY", RuleIDs: []string{"r"}},
			{ID: "r", Kind: "Return", Port: "exit"}, {ID: "other", Kind: "Return", Port: "exit"}},
		Edges: []Edge{{"m", "inside", "Match", "r"}, {"d", "inside", "Default", "other"}, {"f", "inside", "Error", "other"}}}
	if issues := Validate(s, false); len(issues) != 0 {
		t.Fatal(issues)
	}
	result, err := Walk(s, "e", nil, nil, false, 1, 1)
	if err != nil || result.Complete || len(result.Path) != 1 || len(result.Options) != 1 || result.Options[0].EdgeID != "d" || *result.Next != 2 {
		t.Fatal(err, result)
	}
	path := append(result.Path, result.Options[0].Hop, Hop{"a", []string{}})
	result, err = Walk(s, "e", nil, path, true, 0, 10)
	if err != nil || !result.Complete || len(result.Rules) != 1 || result.Rules[0].ID != "r" {
		t.Fatal(err, result)
	}
	path[1].InstancePath = []string{"wrong"}
	if _, err = Walk(s, "e", nil, path, true, 0, 10); err != ErrPath {
		t.Fatal("instance spoofing")
	}
	if _, err = Walk(s, "e", nil, path[:1], true, 0, 10); err != ErrPath {
		t.Fatal("incomplete path")
	}
}
