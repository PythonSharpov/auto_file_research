package runner

import (
	"bytes"
	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"io"
	"strings"
	"testing"
)

func TestRestrictions(t *testing.T) {
	a := strings.Join(docker{"afr-test"}.args("test", "/tmp/job", "image", "main.py", normal, false), " ")
	for _, flag := range []string{"--read-only", "--network none", "--user 65532:65532", "--memory 256m", "--memory-swap 256m", "--cpus 1", "--pids-limit 32", "--cap-drop ALL", "no-new-privileges", "dst=/input,readonly", "--log-driver none"} {
		if !strings.Contains(a, flag) {
			t.Fatal(flag)
		}
	}
	if strings.Contains(a, "docker.sock") || strings.Contains(a, "/site") {
		t.Fatal(a)
	}
	var b bounded
	_, _ = io.Copy(&b, bytes.NewReader(make([]byte, 1<<20)))
	if b.Len() != executor.MaxLog || !b.overflow {
		t.Fatal("unbounded logs")
	}
	if out := (docker{}).run(t.Context(), "", "python:latest", "main.py", normal, executor.Input{}); out.Error != "invalid_image" {
		t.Fatal(out)
	}
}
