package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

const scanPath = "/search/yara"
const ruleRequest = `{"source":"rule demo { strings: $a = \"DEMO_ALPHA\" condition: $a }"}`

// Exercise the real validation queue and dispatcher with deterministic
// executor replies. The Compose search suite runs the actual sandbox.
type scanFixture struct {
	*testing.T
	*pgxpool.Pool
	admin    client
	cfg      ingest.Config
	dispatch http.Handler
	secret   string
}

func scanSetup(t *testing.T) *scanFixture {
	db, _ := setup(t)
	cfg := ingest.Config{Store: t.TempDir(), MaxFileBytes: 1024, MaxFiles: 8, MaxBatchBytes: 2048}
	secret := strings.Repeat("x", 40)
	admin := client{Handler: New(db, cfg, origin, nil)}.login(t, "admin")
	return &scanFixture{t, db, admin, cfg, Dispatcher(db, cfg, secret), secret}
}

func (f *scanFixture) upload(samples ...string) {
	f.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for i, data := range samples {
		part, err := writer.CreateFormFile("files", fmt.Sprintf("sample-%d", i))
		if err != nil {
			f.Fatal(err)
		}
		if _, err = part.Write([]byte(data)); err != nil {
			f.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		f.Fatal(err)
	}
	f.admin.call(f.T, 202, "POST", "/files", body.String(), "Content-Type", writer.FormDataContentType())
}

func (f *scanFixture) send(path string, a executor.Assignment, out executor.Output, want int) string {
	f.Helper()
	out.Schema, out.Attempt = executor.Schema, a.Attempt
	data, err := json.Marshal(out)
	if err != nil {
		f.Fatal(err)
	}
	r := httptest.NewRequest("POST", path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+f.secret)
	r.Header.Set("X-Job", a.Job)
	r.Header.Set("X-Kind", a.Kind)
	r.Header.Set("X-Ticket", a.Token)
	r.Header.Set("X-Attempt", strconv.Itoa(a.Attempt))
	w := httptest.NewRecorder()
	f.dispatch.ServeHTTP(w, r)
	if w.Code != want {
		f.Fatalf("%s status %d, want %d", path, w.Code, want)
	}
	return w.Body.String()
}

func (f *scanFixture) next(kind string) executor.Assignment {
	f.Helper()
	data := f.send("/next", executor.Assignment{Kind: kind}, executor.Output{}, 200)
	var a executor.Assignment
	if json.Unmarshal([]byte(data), &a) != nil || a.Kind != kind || a.Input.Kind != "yara" || a.Job == a.Operation || len(a.Input.Rules) != 1 {
		f.Fatal("invalid task")
	}
	return a
}

func (f *scanFixture) start(who client, key string, status int) map[string]any {
	f.Helper()
	result := make(chan *httptest.ResponseRecorder, 1)
	body := ruleRequest
	if status == 422 {
		body = `{"source":"rule bad {\n condition: }"}`
	}
	go func() { result <- who.send("POST", scanPath, body, "Idempotency-Key", key) }()
	ctx, cancel := context.WithTimeout(f.Context(), 15*time.Second)
	defer cancel()
	for {
		claim, err := queue.AcquireOperation(ctx, f.Pool, "validator")
		if err != nil {
			f.Fatal(err)
		}
		if claim != nil {
			break
		}
		select {
		case w := <-result:
			f.Fatalf("early response %d %s", w.Code, w.Body)
		case <-time.After(15 * time.Millisecond):
		}
	}
	a := f.next("validate")
	if a.Input.Metadata != nil {
		f.Fatal("compiler received a sample")
	}
	out := executor.Output{Payload: []byte(`{"policy":"ANY","route":"Default","matches":[]}`)}
	if status == 422 {
		out = executor.Output{Error: "yara_syntax", Line: 2}
	}
	if status == 503 {
		out = executor.Output{Error: "runner_unavailable"}
	}
	f.send("/complete", a, out, 204)
	select {
	case w := <-result:
		var v map[string]any
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			f.Fatalf("response %d %s", w.Code, w.Body)
		}
		return v
	case <-ctx.Done():
		f.Fatal("validation timed out")
	}
	return nil
}

func (f *scanFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

func TestSearchYaraS10Snapshot(t *testing.T) {
	f := scanSetup(t)
	f.upload("DEMO_ALPHA", "plain", "DEMO_ALPHA")
	id := f.start(f.admin, "start", 202)["job_id"].(string)
	url := scanPath + "/" + id
	f.upload("more DEMO_ALPHA")
	if f.admin.call(t, 202, "POST", scanPath, ruleRequest, "Idempotency-Key", "start")["job_id"] != id {
		t.Fatal("changed snapshot")
	}
	f.admin.call(t, 409, "POST", scanPath, "{}", "Idempotency-Key", "start")
	for range 2 {
		a := f.next("yara_search")
		if a.Operation != id || a.Input.Rules[0].ID != id || a.Input.Child {
			t.Fatal("incorrect source")
		}
		content := f.send("/input", a, executor.Output{}, 200)
		payload := `{"policy":"ANY","route":"Default","matches":[]}`
		switch content {
		case "DEMO_ALPHA":
			payload = fmt.Sprintf(`{"policy":"ANY","route":"Match","matches":[{"id":%q,"rules":["demo"]}]}`, id)
		case "plain":
		default:
			t.Fatal("late upload")
		}
		f.send("/complete", a, executor.Output{Payload: []byte(payload)}, 204)
	}
	f.send("/next", executor.Assignment{Kind: "yara_search"}, executor.Output{}, 204)
	got := f.admin.call(t, 200, "GET", url, "")
	if got["total"] != float64(2) || got["unmatched"] != float64(1) || got["matched"] != float64(1) || got["remaining"] != float64(0) || got["status"] != "completed" || got["source"] != nil {
		t.Fatal(got)
	}
	page := f.admin.call(t, 200, "GET", url+"/results?limit=1", "")
	cur := page["next_cursor"].(string)
	if cur == "" {
		t.Fatal("missing cursor")
	}
	f.admin.call(t, 422, "GET", url+"/results?limit=1&outcome=match&cursor="+cur, "")
	second := f.admin.call(t, 200, "GET", url+"/results?limit=1&cursor="+cur, "")
	if second["next_cursor"] != "" || len(second["items"].([]any)) != 1 {
		t.Fatal(second)
	}
	hit := f.admin.call(t, 200, "GET", url+"/results?outcome=match&sha256="+digest("DEMO_ALPHA"), "")["items"].([]any)
	if len(hit) != 1 || hit[0].(map[string]any)["rules"].([]any)[0] != "demo" {
		t.Fatal(hit)
	}
	var runs int
	if err := f.QueryRow(t.Context(), "SELECT count(*) FROM runs").Scan(&runs); err != nil || runs != 3 {
		t.Fatal(runs, err)
	}
}

func TestSearchYaraS11Errors(t *testing.T) {
	f := scanSetup(t)
	f.admin.call(t, 422, "POST", scanPath, `{"source":"`+strings.Repeat("x", 262145)+`"}`)
	bad := f.start(f.admin, "invalid", 422)
	if bad["code"] != "yara_syntax" || bad["details"].(map[string]any)["line"] != float64(2) {
		t.Fatal(bad)
	}
	f.start(f.admin, "unavailable", 503)
	empty := f.start(f.admin, "empty", 202)["job_id"].(string)
	got := f.admin.call(t, 200, "GET", scanPath+"/"+empty, "")
	if got["status"] != "completed" || got["total"] != float64(0) {
		t.Fatal(got)
	}
	f.upload("missing", "corrupt", "slow", "failure")
	id := f.start(f.admin, "errors", 202)["job_id"].(string)
	for _, s := range []string{"missing", "corrupt"} {
		hash := digest(s)
		path := filepath.Join(f.cfg.Store, "objects", hash[:2], hash[2:4], hash)
		if s == "missing" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("altered"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for range 4 {
		a := f.next("yara_search")
		code := "untrusted engine message"
		switch a.Input.Metadata.SHA256 {
		case digest("missing"):
			f.send("/input", a, executor.Output{}, 404)
			code = "missing_original"
		case digest("corrupt"):
			f.send("/input", a, executor.Output{}, 422)
			code = "corrupt_original"
		case digest("slow"):
			code = "yara_timeout"
		}
		f.send("/complete", a, executor.Output{Error: code}, 204)
	}
	rows := f.admin.call(t, 200, "GET", scanPath+"/"+id+"/results?outcome=error", "")["items"].([]any)
	expected := map[string]bool{"yara_timeout": true, "engine_error": true, "missing_original": true, "corrupt_original": true}
	for _, v := range rows {
		delete(expected, v.(map[string]any)["error_code"].(string))
	}
	if len(expected) != 0 {
		t.Fatal(expected)
	}
	page := f.admin.call(t, 200, "GET", scanPath+"?limit=1", "")
	last := f.admin.call(t, 200, "GET", scanPath+"?limit=1&cursor="+page["next_cursor"].(string), "")
	if last["items"].([]any)[0].(map[string]any)["job_id"] != empty || last["next_cursor"] != "" {
		t.Fatal(last)
	}
}

func TestSearchYaraS12Lease(t *testing.T) {
	f := scanSetup(t)
	f.upload("sample")
	id := f.start(f.admin, "lease", 202)["job_id"].(string)
	a := f.next("yara_search")
	ordinary, err := queue.Acquire(t.Context(), f.Pool, "ordinary")
	if err != nil || ordinary == nil {
		t.Fatal("normal analysis starved", err)
	}
	if err = queue.Finish(t.Context(), f.Pool, *ordinary, nil, ""); err != nil {
		t.Fatal(err)
	}
	f.send("/pulse", a, executor.Output{}, 204)
	f.exec("UPDATE jobs SET lease_until=now() WHERE job_id=$1", a.Job)
	f.send("/complete", a, executor.Output{Error: "yara_timeout"}, 409)
	b := f.next("yara_search")
	if a.Job != b.Job || a.Token == b.Token || b.Attempt != 2 {
		t.Fatal("no redelivery")
	}
	f.send("/complete", a, executor.Output{Error: "yara_timeout"}, 409)
	f.send("/complete", b, executor.Output{Error: "runner_unavailable"}, 204)
	f.exec("UPDATE jobs SET available_at=now() WHERE job_id=$1", b.Job)
	c := f.next("yara_search")
	if c.Attempt != 3 {
		t.Fatal("attempt count")
	}
	out := executor.Output{Payload: []byte(`{"policy":"ANY","route":"Default","matches":[]}`)}
	f.send("/complete", c, out, 204)
	f.send("/complete", c, out, 409)
	got := f.admin.call(t, 200, "POST", scanPath+"/"+id+"/cancel", "")
	if got["unmatched"] != float64(1) || got["errors"] != float64(0) || got["status"] != "completed" {
		t.Fatal(got)
	}
}

func TestSearchYaraS13S14CancelAndRoles(t *testing.T) {
	f := scanSetup(t)
	f.upload("first", "second", "third")
	account := func(name, role string) client {
		f.admin.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":%q,"role":%q,"password":%q}`, name, role, password))
		return client{Handler: f.admin.Handler}.login(t, name)
	}
	author, peer, viewer := account("author", "analyst"), account("peer", "analyst"), account("reader", "viewer")
	viewer.call(t, 403, "POST", scanPath, ruleRequest)
	author.call(t, 403, "POST", scanPath, ruleRequest, "X-CSRF-Token", "")
	author.call(t, 403, "POST", scanPath, ruleRequest, "Origin", "https://invalid.invalid")
	id := f.start(author, "scan", 202)["job_id"].(string)
	url := scanPath + "/" + id
	viewer.call(t, 200, "GET", url, "")
	viewer.call(t, 403, "POST", url+"/cancel", "")
	peer.call(t, 403, "POST", url+"/cancel", "")
	first := f.next("yara_search")
	f.send("/complete", first, executor.Output{Payload: []byte(`{"policy":"ANY","route":"Default","matches":[]}`)}, 204)
	active := f.next("yara_search")
	f.exec("UPDATE users SET role='viewer' WHERE login='author'")
	author.call(t, 403, "POST", url+"/cancel", "")
	for range 2 {
		f.admin.call(t, 200, "POST", url+"/cancel", "")
	}
	f.send("/pulse", active, executor.Output{}, 409)
	f.send("/complete", active, executor.Output{Error: "yara_timeout"}, 409)
	f.send("/next", executor.Assignment{Kind: "yara_search"}, executor.Output{}, 204)
	viewer.Handler = New(f.Pool, f.cfg, origin, nil)
	got := viewer.call(t, 200, "GET", url, "")
	if got["status"] != "cancelled" || got["cancelled"] != float64(2) || got["remaining"] != float64(0) || got["unmatched"] != float64(1) {
		t.Fatal(got)
	}
	if len(viewer.call(t, 200, "GET", url+"/results", "")["items"].([]any)) != 3 {
		t.Fatal("history lost")
	}
}

func TestSearchYaraS12S13ExhaustionAndFinalRace(t *testing.T) {
	f := scanSetup(t)
	f.upload("only original")
	expired := f.start(f.admin, "abandoned", 202)["job_id"].(string)
	for attempt := 1; attempt <= 3; attempt++ {
		a := f.next("yara_search")
		if a.Attempt != attempt {
			t.Fatal("lost lease counter")
		}
		f.exec("UPDATE jobs SET lease_until=now() WHERE job_id=$1", a.Job)
	}
	f.send("/next", executor.Assignment{Kind: "yara_search"}, executor.Output{}, 204)
	rows := f.admin.call(t, 200, "GET", scanPath+"/"+expired+"/results?outcome=error", "")["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["error_code"] != "attempts_exhausted" {
		t.Fatal(rows)
	}

	id := f.start(f.admin, "final", 202)["job_id"].(string)
	a := f.next("yara_search")
	claim := queue.Claim{JobID: a.Job, WorkerID: a.Token, Attempt: a.Attempt, Kind: a.Kind}
	if _, err := queue.SearchContact(t.Context(), f.Pool, &claim); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		<-started
		finished <- queue.CompleteSearch(t.Context(), f.Pool, claim, executor.Output{
			Schema: executor.Schema, Attempt: a.Attempt, Payload: []byte(`{"policy":"ANY","route":"Default","matches":[]}`),
		})
	}()
	close(started)
	got := f.admin.call(t, 200, "POST", scanPath+"/"+id+"/cancel", "")
	err := <-finished
	var indexed int
	if e := f.QueryRow(t.Context(), "SELECT count(*) FROM search_documents WHERE source_id=$1", "scans/"+claim.Task).Scan(&indexed); e != nil {
		t.Fatal(e)
	}
	switch err {
	case nil:
		if got["status"] != "completed" || got["unmatched"] != float64(1) || indexed != 1 {
			t.Fatal(got, indexed)
		}
	case queue.ErrLeaseLost:
		if got["status"] != "cancelled" || got["cancelled"] != float64(1) || indexed != 0 {
			t.Fatal(got, indexed)
		}
	default:
		t.Fatal(err)
	}
}
