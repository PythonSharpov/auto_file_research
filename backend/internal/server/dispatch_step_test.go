package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/graph"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/google/uuid"
)

// TestStepDispatcher drives real leases, SQL transitions and object storage.
// The runner reply is synthetic, so a failed lease can be replayed exactly.
func TestStepDispatcher(t *testing.T) {
	db, _ := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := ingest.Config{Store: t.TempDir(), ChildStore: t.TempDir()}
	secret := strings.Repeat("x", 40)
	handler := Dispatcher(db, cfg, secret)
	id := uuid.NewString()
	source, err := ingest.DescribeChild(io.Discard, strings.NewReader("sample"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.Store, "objects", source.SHA256[:2], source.SHA256[2:4])
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, source.SHA256), []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	s := graph.Snapshot{Root: graph.Document{
		SchemaVersion: graph.Schema, GraphID: uuid.NewString(), Revision: 1,
		Starts: []graph.Start{{ID: "start", Active: true}},
		Nodes: []graph.Node{{ID: "start", Kind: "Start"}, {ID: "extract", Kind: "Action", ModuleID: "zip"},
			{ID: "nested", Kind: "Action", ModuleID: "zip_recursive"}, {ID: "done", Kind: "End", Outcome: "success"}},
		Edges: []graph.Edge{{ID: "one", FromID: "start", Port: "Next", ToID: "extract"}, {ID: "two", FromID: "extract", Port: "Next", ToID: "nested"},
			{ID: "three", FromID: "nested", Port: "Next", ToID: "done"}, {ID: "four", FromID: "extract", Port: "Error", ToID: "done"},
			{ID: "five", FromID: "nested", Port: "Error", ToID: "done"}}}, Limits: graph.DefaultLimits()}
	if _, err = db.Exec(ctx, `WITH file AS (
        INSERT INTO files(sha256,sha1,md5,size,name,format,mime,header,parse_status)
        VALUES($1,$2,$3,$4,'sample','UTF-8','text/plain','{}','ok') RETURNING sha256),
        preview AS (INSERT INTO executions(id,preview,actor,sha256,version,snapshot)
        SELECT $5,true,u.id,f.sha256,'draft',$6 FROM users u CROSS JOIN file f WHERE u.login='admin' RETURNING id)
        INSERT INTO jobs(kind,task_key,execution_id,attempt) SELECT 'preview',id::text,id,0 FROM preview`,
		source.SHA256, source.SHA1, source.MD5, source.Size, id, s); err != nil {
		t.Fatal(err)
	}
	stop := make(chan error, 1)
	go func() { stop <- queue.Run(ctx, db, 1, time.Second) }()
	defer func() {
		cancel()
		if err := <-stop; err != nil {
			t.Error(err)
		}
	}()
	send := func(route string, task executor.Assignment, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", route, body).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("X-Job", task.Job)
		r.Header.Set("X-Kind", task.Kind)
		r.Header.Set("X-Ticket", task.Token)
		r.Header.Set("X-Attempt", strconv.Itoa(task.Attempt))
		handler.ServeHTTP(w, r)
		return w
	}
	next := func() executor.Assignment {
		t.Helper()
		for ctx.Err() == nil {
			var task executor.Assignment
			w := send("/next", task, nil)
			if w.Code == 204 {
				time.Sleep(30 * time.Millisecond)
				continue
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.Kind != "step" || task.Input.Original == nil {
				t.Fatalf("no assignment: status %d", w.Code)
			}
			return task
		}
		t.Fatal("no step before deadline")
		return executor.Assignment{}
	}
	first := next()
	if first.Input.Kind != "zip" || first.Input.Child || send("/input", first, nil).Body.String() != "sample" {
		t.Fatal("root input")
	}
	if _, err = db.Exec(ctx, "UPDATE jobs SET lease_until=clock_timestamp() WHERE job_id=$1", first.Job); err != nil {
		t.Fatal(err)
	}
	task := next()
	if task.Attempt != first.Attempt+1 || task.Token == first.Token || send("/input", first, nil).Code != 409 || send("/pulse", first, nil).Code != 409 {
		t.Fatal("lost lease accepted")
	}
	if send("/pulse", task, nil).Code != 204 {
		t.Fatal("renewal refused")
	}
	child, err := ingest.DescribeChild(io.Discard, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "part0"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Appendf(nil, `{"schema":"ArtifactBatch/v1","mode":"replace","result":{"kind":"json","value":true},"items":[{"ordinal":0,"slot":"part0","label":"data","size":5,"sha256":"%s","emit":true}]}`, child.SHA256)
	body, err := executor.StepReply(dir, task.Input.Kind, executor.Output{Attempt: task.Attempt, Schema: executor.Schema, Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if send("/complete", first, bytes.NewReader(data)).Code != 409 {
		t.Fatal("expired attempt")
	}
	if send("/complete", task, bytes.NewReader(data[:len(data)-1])).Code != 400 {
		t.Fatal("truncated body")
	}
	if w := send("/complete", task, bytes.NewReader(data)); w.Code != 204 {
		t.Fatalf("completion status %d", w.Code)
	}
	if send("/complete", task, bytes.NewReader(data)).Code != 409 {
		t.Fatal("duplicate completion accepted")
	}
	nested := next()
	if nested.Input.Kind != "zip_recursive" || !nested.Input.Child || nested.Input.Original.SHA256 != source.SHA256 ||
		len(nested.Input.Previous) != 1 || send("/input", nested, nil).Body.String() != "hello" {
		t.Fatal("wrong child binding")
	}
	if _, err = os.Stat(filepath.Join(childRoot(cfg, false), child.SHA256)); !os.IsNotExist(err) {
		t.Fatal("leaked into normal run storage")
	}
	report, err := ReconcileArtifacts(ctx, db, cfg, time.Hour)
	if err != nil || report.Dirty() {
		t.Fatal(report, err)
	}
	if err = os.WriteFile(filepath.Join(childRoot(cfg, true), child.SHA256), []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if send("/input", nested, nil).Code != 409 {
		t.Fatal("corrupt sample read")
	}
	report, err = ReconcileArtifacts(ctx, db, cfg, time.Hour)
	if err != nil || len(report.Corrupt) != 1 {
		t.Fatal(report, err)
	}
	if _, err = db.Exec(ctx, "UPDATE users SET role='viewer' WHERE login='admin'"); err != nil {
		t.Fatal(err)
	}
	if send("/pulse", nested, nil).Code != 409 {
		t.Fatal("revoked permissions")
	}
}
