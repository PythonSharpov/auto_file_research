package ingest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
)

const alice = "10000000-0000-0000-0000-000000000001"
const bob = "10000000-0000-0000-0000-000000000002"

func testService(t *testing.T) Service {
	t.Helper()
	s := Service{DB: testdb.New(t), Config: Config{Store: t.TempDir(), Inbox: t.TempDir(), WatchMode: "stable",
		WatchInterval: time.Millisecond, MaxFileBytes: 1024, MaxBatchBytes: 2048, MaxFiles: 32}}
	_, err := s.DB.Exec(t.Context(), `INSERT INTO users(id,login,role) VALUES($1,'alice','analyst'),($2,'bob','analyst')`, alice, bob)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request(t *testing.T, pairs ...string) *http.Request {
	t.Helper()
	buf := new(bytes.Buffer)
	writer := multipart.NewWriter(buf)
	for i := 0; i < len(pairs); i += 2 {
		part, err := writer.CreateFormFile("files", pairs[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, pairs[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/files", buf).WithContext(t.Context())
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.Header.Set("X-Request-ID", "request-test")
	r.ContentLength = -1 // Exercise the same limit without a Content-Length header.
	return r
}

func assertCount(t *testing.T, s Service, table string, n int) {
	t.Helper()
	var got int
	if err := s.DB.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != n {
		t.Errorf("%s count = %d, want %d", table, got, n)
	}
}

func assertProblem(t *testing.T, err error, code string) {
	t.Helper()
	var p *Problem
	if !errors.As(err, &p) || p.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

// G04/G09: early bad parts must not cause loss of subsequent files.
func TestUploadAndLimits(t *testing.T) {
	s := testService(t)
	s.Config.MaxFileBytes = 3
	b, err := s.Upload(request(t, "../bad", "a", "oversized", "long", "док", "abc", "empty", "", "copy", "abc"), alice, "rest", "u")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Items) != 5 || b.Items[0].Name != "Без имени" || *b.Items[0].ErrorCode != "invalid_name" ||
		*b.Items[1].ErrorCode != "file_too_large" || b.Items[2].Status != "new" || b.Items[3].Status != "new" ||
		b.Items[4].Status != "duplicate" || *b.Items[4].RunID != *b.Items[2].RunID {
		t.Fatalf("unexpected receipt: %+v", b)
	}
	replay, err := s.Batch(t.Context(), b.BatchID)
	if err != nil || !reflect.DeepEqual(b, replay) {
		t.Fatalf("read batch: %+v, %v", replay, err)
	}
	var status string
	if err := s.DB.QueryRow(t.Context(), "SELECT parse_status FROM files WHERE size=0").Scan(&status); err != nil || status != "empty" {
		t.Fatal(status, err)
	}
	_, err = s.Upload(request(t, "../bad", "b", "oversized", "long", "док", "abc", "empty", "", "copy", "abc"), alice, "rest", "u")
	assertProblem(t, err, "idempotency_conflict")
	s.Config.MaxBatchBytes = 4
	_, err = s.Upload(request(t, "one", "123", "two", "45"), alice, "rest", "")
	assertProblem(t, err, "batch_too_large")
	s.Config.MaxFiles = 1
	_, err = s.Upload(request(t, "one", "1", "two", "2"), alice, "rest", "")
	assertProblem(t, err, "too_many_files")
	r := request(t, "one", "1")
	r.Header.Set("Content-Type", "text/plain")
	_, err = s.Upload(r, alice, "rest", "")
	assertProblem(t, err, "multipart_required")
	_, err = s.Upload(request(t), alice, "rest", "")
	assertProblem(t, err, "missing_files")
	r = request(t, "one", "1")
	r.Body = io.NopCloser(io.MultiReader(r.Body, strings.NewReader(strings.Repeat("x", 1<<20))))
	_, err = s.Upload(r, alice, "rest", "")
	assertProblem(t, err, "batch_too_large")
	assertCount(t, s, "batches", 1)
	assertCount(t, s, "files", 2)
	assertCount(t, s, "jobs", 2)
	assertNoTemps(t, s)
}

// G06: two personal accounts and the watcher race on the same bytes.
func TestConcurrentChannels(t *testing.T) {
	s := testService(t)
	w := watcher{Service: s}
	if err := os.WriteFile(filepath.Join(s.Config.Inbox, "file"), []byte("identical"), 0600); err != nil {
		t.Fatal(err)
	}
	if d, err := w.scan(t.Context()); err != nil || d.Pending != 1 {
		t.Fatal(d, err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, who := range []struct{ id, channel string }{{alice, "web"}, {bob, "rest"}} {
		r := request(t, who.channel, "identical")
		wg.Go(func() {
			<-start
			if _, err := s.Upload(r, who.id, who.channel, "shared"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		<-start
		if d, err := w.scan(t.Context()); err != nil || d.Accepted != 1 {
			t.Error(d, err)
		}
	})
	close(start)
	wg.Wait()
	for _, table := range []string{"files", "jobs", "runs", "watch_entries"} {
		assertCount(t, s, table, 1)
	}
	for _, table := range []string{"batches", "batch_items", "audit_events"} {
		assertCount(t, s, table, 3)
	}
	var identities, channels int
	err := s.DB.QueryRow(t.Context(), `SELECT count(DISTINCT b.actor_id),count(DISTINCT b.channel)
  FROM batches b JOIN users u ON u.id=b.actor_id AND b.actor_login=u.login WHERE b.created_at IS NOT NULL`).Scan(&identities, &channels)
	if err != nil || identities != 3 || channels != 3 {
		t.Error(identities, channels, err)
	}
	files, err := filepath.Glob(filepath.Join(s.Config.Store, "objects", "*", "*", "*"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	assertNoTemps(t, s)
}

// G07: concurrent retries, different actors, operation names and mismatches.
func TestReplayScope(t *testing.T) {
	s := testService(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	var ids [4]string
	for i := range ids {
		r := request(t, "a", "first")
		wg.Go(func() {
			b, err := s.Upload(r, alice, "rest", "key")
			if err != nil {
				t.Error(err)
			}
			ids[i] = b.BatchID
		})
	}
	wg.Wait()
	for _, v := range ids {
		if v == "" || v != ids[0] {
			t.Fatal(ids)
		}
	}
	b, err := s.Batch(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	sha := *b.Items[0].SHA256
	for _, pair := range [][]string{{"renamed", "first"}, {"a", "second"}} {
		_, err = s.Upload(request(t, pair...), alice, "web", "key")
		assertProblem(t, err, "idempotency_conflict")
	}
	other, err := s.Upload(request(t, "a", "first"), bob, "rest", "key")
	if err != nil || other.BatchID == ids[0] || other.Items[0].Status != "duplicate" {
		t.Fatal(other, err)
	}
	for i := range ids {
		wg.Go(func() {
			id, err := s.Reanalyze(ctx, alice, sha, "key", fmt.Sprintf("again%d", i))
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	for _, v := range ids {
		if v == "" || v != ids[0] {
			t.Fatal(ids)
		}
	}
	_, err = s.Reanalyze(ctx, alice, strings.Repeat("0", 64), "key", "x")
	assertProblem(t, err, "idempotency_conflict")
	if _, err = s.Reanalyze(ctx, bob, sha, "key", "bob"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Reanalyze(ctx, alice, sha, "new-key", "alice"); err != nil {
		t.Fatal(err)
	}
	assertCount(t, s, "batches", 2)
	assertCount(t, s, "runs", 4)
	assertCount(t, s, "jobs", 4)
	assertCount(t, s, "audit_events", 11)
}

// G10: storage failures never claim a successful registration.
func TestStorageFailure(t *testing.T) {
	s := testService(t)
	if err := os.WriteFile(filepath.Join(s.Config.Store, "objects"), []byte("obstacle"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := s.Upload(request(t, "x", "abc"), alice, "rest", "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Items[0].Status != "rejected" || *b.Items[0].ErrorCode != "object_conflict" {
		t.Fatal(b)
	}
	assertCount(t, s, "files", 0)
	assertCount(t, s, "runs", 0)
	assertNoTemps(t, s)
}

func assertNoTemps(t *testing.T, s Service) {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(s.Config.Store, "tmp"))
	if err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
