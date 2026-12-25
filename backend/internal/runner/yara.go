package runner

import (
	"encoding/json"
	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"regexp"
	"strings"
)

var ruleName = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]{0,127}$")

// Apply ANY/ALL to library entries, never to the number of matching rules.
func validateMatches(raw json.RawMessage, in executor.Input) (json.RawMessage, error) {
	var found map[string][]string
	if len(in.Rules) == 0 || executor.Decode(raw, &found) != nil || found == nil || in.Policy != "ANY" && in.Policy != "ALL" {
		return nil, executor.ErrInvalid
	}
	matches := []map[string]any{}
	for _, rule := range in.Rules {
		ns := "r" + strings.ReplaceAll(rule.ID, "-", "")
		names, ok := found[ns]
		if !ok {
			continue
		}
		if len(names) == 0 {
			return nil, executor.ErrInvalid
		}
		for _, name := range names {
			if !ruleName.MatchString(name) {
				return nil, executor.ErrInvalid
			}
		}
		matches = append(matches, map[string]any{"id": rule.ID, "rules": names})
		delete(found, ns)
	}
	if len(found) > 0 {
		return nil, executor.ErrInvalid
	}
	route := "Default"
	if len(matches) == len(in.Rules) || in.Policy == "ANY" && len(matches) > 0 {
		route = "Match"
	}
	return json.Marshal(map[string]any{"route": route, "matches": matches, "policy": in.Policy})
}
