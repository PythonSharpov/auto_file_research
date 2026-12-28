package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
)

// Stop before container creation: an unverified original must never get as
// far as Docker. An unrelated transport failure is transient, not corruption.
func TestSearchYaraRunnerInput(t *testing.T) {
	for status, want := range map[int]string{404: "missing_original", 422: "corrupt_original", 503: "input_unavailable"} {
		t.Run(want, func(t *testing.T) {
			reply := make(chan executor.Output, 1)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Kind") != "yara_search" {
					t.Error("wrong lane")
					w.WriteHeader(400)
					return
				}
				switch r.URL.Path {
				case "/next":
					_ = json.NewEncoder(w).Encode(executor.Assignment{Schema: executor.Schema, Kind: "yara_search", Attempt: 1, Job: "test", Token: "lease",
						Input: executor.Input{Kind: "yara", Metadata: &executor.Metadata{Size: 1}}})
				case "/input":
					w.WriteHeader(status)
				case "/complete":
					var out executor.Output
					if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
						t.Error(err)
					}
					reply <- out
					w.WriteHeader(204)
				default:
					w.WriteHeader(400)
				}
			}))
			defer api.Close()
			c := client{url: api.URL, http: api.Client(), root: t.TempDir()}
			if err := c.once(t.Context(), "yara_search"); err != nil {
				t.Fatal(err)
			}
			select {
			case out := <-reply:
				if out.Error != want || out.Attempt != 1 || len(out.Payload) != 0 || out.Logs != "" {
					t.Fatal(out)
				}
			default:
				t.Fatal("no reply")
			}
		})
	}
}
