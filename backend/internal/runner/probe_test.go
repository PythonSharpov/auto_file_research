package runner

import (
	"context"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
)

func TestImageProbeRetry(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, want string
		cancel                    bool
		calls                     int
	}{
		{"healthy", "", "", "", false, 1},
		{"slow docker", "timeout", "", "", false, 2},
		{"unavailable", "runner_unavailable", "runner_unavailable", "runner_unavailable", false, 2},
		{"deadline", "timeout", "timeout", "timeout", false, 2},
		{"cancelled", "timeout", "", "timeout", true, 1},
		{"isolation", "isolation_unavailable", "", "isolation_unavailable", false, 1},
		{"memory", "memory_limit", "", "memory_limit", false, 1},
		{"bad frame", "invalid_result", "", "invalid_result", false, 1},
		{"retry denied", "runner_unavailable", "isolation_unavailable", "isolation_unavailable", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			result := imageProbe(ctx, func() executor.Output {
				calls++
				if tc.cancel {
					cancel()
				}
				if calls == 1 {
					return executor.Output{Error: tc.first}
				}
				return executor.Output{Error: tc.second}
			})
			if calls != tc.calls || result.Error != tc.want {
				t.Fatalf("calls=%d, error=%q", calls, result.Error)
			}
		})
	}
}
