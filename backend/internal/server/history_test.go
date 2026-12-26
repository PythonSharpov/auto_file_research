package server

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
)

// Publish v2 and reanalyze while all workers are stopped. Even on restart
// the earlier run must enter v1 and legacy work must remain initial-v1.
func TestActivationBeforeWorkerStart(t *testing.T) {
	db, c := setup(t)
	admin := c.login(t, "admin")
	upload := func(input string) map[string]any {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		part, err := w.CreateFormFile("files", "file.bin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(input)); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		b := admin.call(t, 202, "POST", "/files", body.String(), "Content-Type", w.FormDataContentType())
		return b["items"].([]any)[0].(map[string]any)
	}
	doc := func(leaf string) string {
		return fmt.Sprintf(`{"starts":[{"id":"s","active":true}],
  "nodes":[{"id":"s","kind":"Start"},{"id":%q,"kind":"End","outcome":"success"}],
  "edges":[{"id":"next","from_id":"s","port":"Next","to_id":%q}]}`, leaf, leaf)
	}
	old := upload("legacy")
	id := admin.call(t, 201, "POST", "/graphs", `{"name":"test","document":`+doc("first")+"}")["id"].(string)
	path := "/graphs/" + id
	publish := func(rev int, prior string) string {
		version := admin.call(t, 201, "POST", path+"/publish", fmt.Sprintf(`{"revision":%d}`, rev))["version_id"].(string)
		admin.call(t, 200, "POST", path+"/versions/"+version+"/activate", fmt.Sprintf(`{"expected_version_id":%q}`, prior))
		return version
	}
	v1 := publish(1, "")
	one := upload("current")
	admin.call(t, 200, "PUT", path+"/draft", `{"revision":1,"document":`+doc("second")+"}")
	v2 := publish(2, v1)
	if upload("current")["status"] != "duplicate" {
		t.Fatal("duplicate accepted")
	}
	file := "/files/" + one["sha256"].(string)
	two := admin.call(t, 202, "POST", file+"/reanalyze", "", "Idempotency-Key", "repeat")
	preview := admin.call(t, 202, "POST", "/previews", fmt.Sprintf(`{"graph_id":%q,"revision":2,"sha256":%q}`, id, one["sha256"]))["id"].(string)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	done := make(chan error, 1)
	go func() { done <- queue.Run(ctx, db, 3, time.Second) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for {
		var empty bool
		if err := db.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM jobs)").Scan(&empty); err != nil {
			t.Fatal(err)
		}
		if empty {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if view := admin.call(t, 200, "GET", "/previews/"+preview, ""); view["status"] != "succeeded" || len(view["items"].([]any)) != 2 {
		t.Fatal(view)
	}
	admin.call(t, 404, "GET", "/runs/"+preview+"/steps", "")
	if got := admin.call(t, 200, "GET", file+"/runs", ""); len(got["items"].([]any)) != 2 {
		t.Fatal(got)
	}
	legacy := admin.call(t, 200, "GET", "/runs/"+old["run_id"].(string), "")
	if legacy["version"] != "initial-v1" || len(legacy["trace"].([]any)) != 1 {
		t.Fatal(legacy)
	}
	for _, test := range []struct {
		item          map[string]any
		version, leaf string
	}{{one, v1, "first"}, {two, v2, "second"}} {
		url := "/runs/" + test.item["run_id"].(string)
		page := admin.call(t, 200, "GET", url+"/steps?limit=1", "")
		if page["version"] != test.version || page["next_cursor"] != "1" {
			t.Fatal(page)
		}
		last := admin.call(t, 200, "GET", url+"/steps?cursor=1&start_id=s", "")["items"].([]any)[0].(map[string]any)
		if last["node_id"] != test.leaf {
			t.Fatal(last)
		}
		detail := admin.call(t, 200, "GET", url+"/steps/"+last["activation_id"].(string), "")
		if len(detail["artifacts"].([]any)) != 1 {
			t.Fatal(detail)
		}
		admin.call(t, 200, "GET", url+"/results", "")
	}
}
