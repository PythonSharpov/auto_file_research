package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeInput(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, w *watcher) scanStats {
	t.Helper()
	d, err := w.scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// G08: an ordinary producer writes .part and atomically renames after close.
func TestStableWatcherRestart(t *testing.T) {
	s := testService(t)
	w := watcher{Service: s}
	final := filepath.Join(s.Config.Inbox, "data")
	writeInput(t, final+".part", "incomplete")
	if d := scan(t, &w); d.Scanned != 0 {
		t.Fatal(d)
	}
	writeInput(t, final+".part", "abc")
	if err := os.Rename(final+".part", final); err != nil {
		t.Fatal(err)
	}
	if d := scan(t, &w); d.Pending != 1 {
		t.Fatal(d)
	}
	if d := scan(t, &w); d.Accepted != 1 {
		t.Fatal(d)
	}
	w = watcher{Service: s}
	if d := scan(t, &w); d.Pending != 0 || d.Accepted != 0 {
		t.Fatal(d)
	}
	stale, _, err := fingerprint(final, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, final, "new content")
	if status, err := w.record(t.Context(), "data", stale); err != nil || status != "pending" {
		t.Fatal(status, err)
	}
	if d := scan(t, &w); d.Pending != 1 {
		t.Fatal(d)
	}
	if d := scan(t, &w); d.Accepted != 1 {
		t.Fatal(d)
	}
	assertCount(t, s, "batches", 2)
	assertCount(t, s, "watch_entries", 1)
	assertCount(t, s, "files", 2)
	if data, err := os.ReadFile(final); err != nil || string(data) != "new content" {
		t.Fatal(string(data), err)
	}
}

func TestReadyWatcherConcurrent(t *testing.T) {
	s := testService(t)
	s.Config.WatchMode = "ready"
	w := watcher{Service: s}
	path := filepath.Join(s.Config.Inbox, "file")
	writeInput(t, path, "first")
	if d := scan(t, &w); d.Pending != 1 {
		t.Fatal(d)
	}
	marker := path + ".ready"
	writeInput(t, marker, "")
	if d := scan(t, &w); d.Accepted != 1 {
		t.Fatal(d)
	}
	writeInput(t, path, "second")
	before := time.Now().Add(-time.Hour)
	if err := os.Chtimes(marker, before, before); err != nil {
		t.Fatal(err)
	}
	if d := scan(t, &w); d.Pending != 1 {
		t.Fatal(d)
	}
	writeInput(t, marker, "ready")
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			worker := watcher{Service: s}
			if _, err := worker.scan(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assertCount(t, s, "watch_entries", 1)
	assertCount(t, s, "batches", 2)
	assertCount(t, s, "runs", 2)
	assertNoTemps(t, s)
}

func TestWatcherMixedAndLinked(t *testing.T) {
	s := testService(t)
	s.Config.MaxFileBytes = 5
	w := watcher{Service: s}
	for name, data := range map[string]string{"a": "same", "b": "same", "big": "too big", ".hidden": "x", "~$tmp": "y", "x.tmp": "x", "z.part": "z", "orig": "secret"} {
		writeInput(t, filepath.Join(s.Config.Inbox, name), data)
	}
	if err := os.Mkdir(filepath.Join(s.Config.Inbox, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Config.Inbox, "orig")
	if err := os.Link(path, filepath.Join(s.Config.Inbox, "linked")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if err := os.Symlink(path, filepath.Join(s.Config.Inbox, "symlink")); err != nil {
			t.Fatal(err)
		}
	}
	if d := scan(t, &w); d.Pending != 3 || d.Scanned != 3 {
		t.Fatal(d)
	}
	d := scan(t, &w)
	if d.Accepted != 2 || d.Duplicates != 1 || d.Failed != 1 || !reflect.DeepEqual(d.Errors, []failure{{"big", "file_too_large"}}) {
		t.Fatal(d)
	}
	assertCount(t, s, "batches", 2)
	assertCount(t, s, "watch_entries", 2)
	assertCount(t, s, "files", 1)
	assertNoTemps(t, s)
}

// G10: fail the journal write after linking the file, recover the orphan, then
// detect corruption and missing objects without deleting or rerunning anything.
func TestRollbackAndReconcile(t *testing.T) {
	s := testService(t)
	ctx := t.Context()
	w := watcher{Service: s}
	const abc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	path := filepath.Join(s.Config.Inbox, "input")
	writeInput(t, path, "abc")
	scan(t, &w)
	if _, err := s.DB.Exec(ctx, "ALTER TABLE watch_entries ADD CONSTRAINT fail_test CHECK(false)"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scan(ctx); err == nil {
		t.Fatal("expected journal failure")
	}
	assertCount(t, s, "batches", 0)
	assertCount(t, s, "runs", 0)
	assertCount(t, s, "jobs", 0)
	assertCount(t, s, "watch_entries", 0)
	assertCount(t, s, "audit_events", 0)
	assertNoTemps(t, s)
	if r, err := s.Reconcile(ctx, time.Hour); err != nil || !reflect.DeepEqual(r.Orphans, []string{abc}) {
		t.Fatal(r, err)
	}
	if _, err := s.DB.Exec(ctx, "ALTER TABLE watch_entries DROP CONSTRAINT fail_test"); err != nil {
		t.Fatal(err)
	}
	if d := scan(t, &w); d.Accepted != 1 {
		t.Fatal(d)
	}
	if r, err := s.Reconcile(ctx, time.Hour); err != nil || r.Dirty() {
		t.Fatal(r, err)
	}
	dest, err := s.objectPath(abc)
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, dest, "truncated")
	_, err = s.OpenVerified(abc, 3)
	assertProblem(t, err, "corrupt_original")
	writeInput(t, dest, "bad")
	if r, err := s.Reconcile(ctx, time.Hour); err != nil || !reflect.DeepEqual(r.Corrupt, []string{abc}) {
		t.Fatal(r, err)
	}
	_, err = s.Reanalyze(ctx, alice, abc, "again", "test")
	assertProblem(t, err, "corrupt_original")
	if err = os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	_, err = s.Reanalyze(ctx, alice, abc, "again", "test")
	assertProblem(t, err, "missing_original")
	tmp := filepath.Join(s.Config.Store, "tmp", "old.part")
	writeInput(t, tmp, "partial")
	past := time.Now().Add(-2 * time.Hour)
	if err = os.Chtimes(tmp, past, past); err != nil {
		t.Fatal(err)
	}
	r, err := s.Reconcile(ctx, time.Hour)
	if err != nil || !reflect.DeepEqual(r.Missing, []string{abc}) || !reflect.DeepEqual(r.StaleTemps, []string{"old.part"}) {
		t.Fatal(r, err)
	}
	if _, err = os.Stat(tmp); err != nil {
		t.Fatal(err)
	}
	restored, err := s.Upload(request(t, "new", "abc"), alice, "rest", "restore")
	if err != nil || restored.Items[0].Status != "duplicate" {
		t.Fatal(restored, err)
	}
	assertCount(t, s, "runs", 1)
}

type interrupted struct{ data *strings.Reader }

func (r interrupted) Read(p []byte) (int, error) {
	if r.data.Len() == 0 {
		return 0, errors.New("interrupted transfer")
	}
	return r.data.Read(p)
}

func TestReadFailureAndChanges(t *testing.T) {
	s := Service{Config: Config{Store: t.TempDir(), Inbox: t.TempDir(), MaxFileBytes: 1024, WatchMode: "stable"}}
	if _, err := s.stage(t.Context(), interrupted{strings.NewReader("abc")}, "data"); err == nil {
		t.Fatal("expected read failure")
	}
	assertNoTemps(t, s)
	w := watcher{Service: s}
	path := filepath.Join(s.Config.Inbox, "data")
	writeInput(t, path, "first")
	f, err := openRegular(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	stamp, _, err := fingerprint(path, f)
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, path, "complete")
	after, _, err := fingerprint(path, f)
	if err != nil || after == stamp || w.unchanged(path, stamp) {
		t.Fatal("file changed while open", err)
	}
}
