package runner

import (
	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"strings"
	"testing"
)

func TestDeadlines(t *testing.T) {
	if deadlineError("yara") != "yara_timeout" || deadlineError("action") != "timeout" {
		t.Fatal("timeout misclassified")
	}
}
func TestNamespaces(t *testing.T) {
	for _, policy := range []string{"ANY", "ALL"} {
		in := executor.Input{Policy: policy, Rules: []executor.Rule{{ID: "a"}, {ID: "b"}}}
		for raw, want := range map[string]bool{`{"ra":["x","y"]}`: policy == "ANY", `{"ra":["x"],"rb":["x"]}`: true, `{}`: false} {
			b, err := validateMatches([]byte(raw), in)
			if err != nil || strings.Contains(string(b), `"Match"`) != want {
				t.Fatal(string(b), err)
			}
		}
		if _, err := validateMatches([]byte(`{"rc":["x"]}`), in); err == nil {
			t.Fatal("unknown namespace")
		}
	}
}
