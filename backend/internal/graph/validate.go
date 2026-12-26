package graph

import (
	"encoding/json"
	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"regexp"
	"slices"
	"strings"
)

type Issue struct {
	Code         string   `json:"code"`
	InstancePath []string `json:"instance_path"`
	NodeID       string   `json:"node_id"`
	Port         string   `json:"port"`
	RowID        string   `json:"row_id"`
	Message      string   `json:"message"`
}

var imageDigest = regexp.MustCompile("^sha256:[0-9a-f]{64}$")

func identifier(id string) bool {
	return len(id) <= 128 && strings.TrimSpace(id) != "" && strings.TrimSpace(id) == id
}

// Validate traverses the call graph in postorder. A version can be reused
// arbitrarily many times. A reference to a grey vertex is a recursive call.
// Each local flow is then checked independently, including dormant starts.
func Validate(s Snapshot, group bool) []Issue {
	issues := []Issue{}
	path := []string{}
	report := func(code, id, port, row, message string) {
		if len(issues) < 256 {
			issues = append(issues, Issue{code, slices.Clone(path), id, port, row, message})
		}
	}
	type frame struct {
		key  string
		doc  Document
		next int
	}
	stack := []frame{{doc: s.Root}}
	color := map[string]int{"": 1}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next == len(top.doc.Nodes) {
			validateLocal(s, top.doc, group || len(stack) > 1, report)
			color[top.key] = 2
			stack = stack[:len(stack)-1]
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			continue
		}
		n := top.doc.Nodes[top.next]
		top.next++
		if n.Kind != "Group" {
			continue
		}
		d, ok := s.Groups[n.GroupID]
		if !ok || n.GroupID == "" {
			report("group_missing", n.ID, "", "", "Версия группы не опубликована.")
			continue
		}
		switch color[n.GroupID] {
		case 1:
			report("group_cycle", n.ID, "", "", "Циклическая ссылка на группу.")
		case 0:
			color[n.GroupID] = 1
			stack = append(stack, frame{key: n.GroupID, doc: d})
			path = append(path, n.ID)
		}
	}
	return issues
}

type port struct{ from, name string }

func validateLocal(s Snapshot, d Document, group bool, report func(string, string, string, string, string)) {
	i := Build(d)
	errAt := func(code, id, message string) { report(code, id, "", "", message) }
	if d.SchemaVersion != Schema {
		errAt("schema_version", "", "Ожидается Graph/v1.")
	}
	starts := map[string]bool{}
	roots := []string{}
	active := false
	for _, st := range d.Starts {
		if starts[st.ID] || i.Nodes[st.ID].Kind != "Start" || group {
			errAt("invalid_start", st.ID, "Проверьте ссылку на Start.")
		}
		starts[st.ID] = true
		roots = append(roots, st.ID)
		active = active || st.Active
	}
	if group {
		if _, ok := i.Nodes[d.EntryID]; !ok || len(i.Incoming[d.EntryID]) != 0 {
			errAt("invalid_entry", d.EntryID, "Нужна единственная точка входа без входящих рёбер.")
		}
		roots = []string{d.EntryID}
		if len(d.Outputs) == 0 || !executor.Routes(d.Outputs) {
			errAt("invalid_outputs", "", "Нужны уникальные имена выходов группы.")
		}
		for _, p := range d.Outputs {
			if len(i.Returns[p]) == 0 {
				report("return_missing", "", p, "", "Нет Return для этого выхода.")
			}
		}
	} else {
		if !active {
			errAt("no_active_start", "", "Включите хотя бы один Start.")
		}
		if d.EntryID != "" || len(d.Outputs) > 0 {
			errAt("invalid_root", "", "Entry и выходы допустимы только внутри группы.")
		}
	}
	areas := map[string]bool{}
	for _, a := range d.Areas {
		if areas[a.ID] || !identifier(a.ID) || strings.TrimSpace(a.Name) == "" || a.Width <= 0 || a.Height <= 0 {
			errAt("invalid_area", a.ID, "Проверьте ID, название и границы области.")
		}
		areas[a.ID] = true
	}
	outs := map[port]string{}
	edges := map[string]bool{}
	for _, e := range d.Edges {
		bad := func(code, msg string) { report(code, e.FromID, e.Port, e.ID, msg) }
		if edges[e.ID] || !identifier(e.ID) {
			bad("edge_id", "ID ребра пуст или повторяется.")
		}
		edges[e.ID] = true
		if _, ok := i.Nodes[e.FromID]; !ok {
			bad("missing_source", "Нет исходного узла.")
		}
		if _, ok := i.Nodes[e.ToID]; !ok {
			bad("missing_target", "Нет целевого узла.")
		}
		p := port{e.FromID, e.Port}
		if _, ok := outs[p]; ok {
			bad("duplicate_port", "У выхода уже есть цель.")
		}
		outs[p] = e.ToID
	}
	nodes := map[string]bool{}
	for _, n := range d.Nodes {
		bad := func(code, msg string) { errAt(code, n.ID, msg) }
		if nodes[n.ID] || !identifier(n.ID) {
			bad("node_id", "ID узла пуст или повторяется.")
		}
		nodes[n.ID] = true
		if n.AreaID != "" && !areas[n.AreaID] {
			bad("missing_area", "Область не найдена.")
		}
		if len(n.Params) > 0 {
			var params map[string]any
			if n.Kind != "Action" || len(n.Params) > 65536 || json.Unmarshal(n.Params, &params) != nil || params == nil {
				bad("invalid_params", "Параметры действия должны быть объектом JSON до 64 КиБ.")
			}
		}
		var ports []string
		switch n.Kind {
		case "Start":
			if group || !starts[n.ID] || len(i.Incoming[n.ID]) != 0 {
				bad("invalid_start", "Start должен быть объявлен и не иметь входов.")
			}
			ports = []string{"Next"}
		case "Jump", "Merge":
			if n.Kind == "Merge" && len(i.Incoming[n.ID]) < 2 {
				bad("merge_inputs", "Нужно минимум два входа.")
			}
			ports = []string{"Next"}
		case "End":
			if group || n.Outcome != "success" && n.Outcome != "failure" {
				bad("invalid_end", "Нужен исход success или failure во внешней схеме.")
			}
		case "Return":
			if !group || !slices.Contains(d.Outputs, n.Port) {
				report("invalid_return", n.ID, n.Port, "", "Неизвестный выход группы.")
			}
		case "Group":
			ports = s.Groups[n.GroupID].Outputs
		case "Action", "PythonCondition":
			purpose := "action"
			ports = []string{"Next", "Error"}
			if n.Kind == "PythonCondition" {
				purpose = "condition"
				ports = []string{"Match", "Default", "Error"}
			} else if n.ModuleID == "zip" || n.ModuleID == "zip_recursive" {
				break
			}
			dep, ok := s.Library[n.ModuleID]
			if !ok || dep.Purpose != purpose || strings.TrimSpace(dep.Source) == "" || !imageDigest.MatchString(dep.Image) || !executor.Routes(dep.Routes) || purpose == "action" && len(dep.Routes) > 0 {
				bad("invalid_module", "Нужен опубликованный модуль нужного типа с готовым окружением.")
			}
			ports = append(ports, dep.Routes...)
		case "YaraCondition":
			ports = []string{"Match", "Default", "Error"}
			if n.Policy != "ANY" && n.Policy != "ALL" || len(n.RuleIDs) == 0 || len(n.RuleIDs) > 64 {
				bad("invalid_yara", "Укажите ANY или ALL и от 1 до 64 версий.")
			}
			seen := map[string]bool{}
			for _, id := range n.RuleIDs {
				dep, ok := s.Library[id]
				if seen[id] || !ok || dep.Purpose != "yara" || strings.TrimSpace(dep.Source) == "" {
					report("invalid_rule", n.ID, "", id, "Нужна отдельная опубликованная версия правила.")
				}
				seen[id] = true
			}
		default:
			bad("unknown_kind", "Неизвестный тип узла.")
		}
		for _, p := range ports {
			if _, ok := outs[port{n.ID, p}]; !ok {
				report("unconnected", n.ID, p, "", "Выберите цель перехода.")
			}
		}
		for _, e := range i.Outgoing[n.ID] {
			if !slices.Contains(ports, e.Port) {
				report("unknown_port", n.ID, e.Port, e.ID, "У узла нет такого выхода.")
			}
		}
	}

	reached := map[string]bool{}
	for len(roots) > 0 {
		id := roots[0]
		roots = roots[1:]
		if reached[id] {
			continue
		}
		reached[id] = true
		for _, e := range i.Outgoing[id] {
			roots = append(roots, e.ToID)
		}
	}
	type cursor struct {
		id   string
		next int
	}
	visited := map[string]int{}
	for _, n := range d.Nodes {
		if !reached[n.ID] {
			errAt("unreachable", n.ID, "Узел недостижим.")
		}
		if visited[n.ID] != 0 {
			continue
		}
		visited[n.ID] = 1
		stack := []cursor{{id: n.ID}}
		for len(stack) > 0 {
			t := &stack[len(stack)-1]
			a := i.Outgoing[t.id]
			if t.next == len(a) {
				visited[t.id] = 2
				stack = stack[:len(stack)-1]
				continue
			}
			e := a[t.next]
			t.next++
			switch visited[e.ToID] {
			case 1:
				report("cycle", e.FromID, e.Port, e.ID, "Переход образует цикл.")
			case 0:
				visited[e.ToID] = 1
				stack = append(stack, cursor{id: e.ToID})
			}
		}
	}
	sets := map[string]bool{}
	occupied := map[string]bool{}
	for _, set := range d.OrderedSets {
		entry := port{set.FromID, set.Port}
		if !identifier(set.ID) || sets[set.ID] || len(set.Conditions) == 0 || outs[entry] != set.Conditions[0] || !nodes[set.FallbackID] {
			report("ordered_set", set.FromID, set.Port, set.ID, "Проверьте начало и запасную цель таблицы.")
		}
		sets[set.ID] = true
		in := map[string]bool{}
		for _, id := range set.Conditions {
			in[id] = true
		}
		for j, id := range set.Conditions {
			target := set.FallbackID
			if j+1 < len(set.Conditions) {
				target = set.Conditions[j+1]
			}
			kind := i.Nodes[id].Kind
			if occupied[id] || kind != "PythonCondition" && kind != "YaraCondition" || outs[port{id, "Default"}] != target || j > 0 && len(i.Incoming[id]) != 1 || in[set.FallbackID] {
				report("ordered_set", id, "Default", set.ID, "Нарушен порядок или есть внешний вход в середину таблицы.")
			}
			occupied[id] = true
			for _, e := range i.Outgoing[id] {
				if e.Port != "Default" && in[e.ToID] {
					report("ordered_set", id, e.Port, set.ID, "Из строки к строке разрешён только Default.")
				}
			}
		}
	}
}
