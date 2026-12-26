package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The caller cannot select a namespace, path, input digest, or child object.
// These are derived from the active attempt and the server's artifact binding.
func childRoot(cfg ingest.Config, preview bool) string {
	root := cfg.ChildStore
	if root == "" {
		root = filepath.Join(cfg.Store, "children")
	}
	if preview {
		return filepath.Join(root, "previews")
	}
	return filepath.Join(root, "runs")
}

func (a *API) dispatchStep(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	attempt, err := strconv.Atoi(r.Header.Get("X-Attempt"))
	if err != nil || attempt < 1 {
		w.WriteHeader(400)
		return
	}
	claim, in, preview, err := queue.StepContact(ctx, a.pool, r.Header.Get("X-Job"), attempt, r.Header.Get("X-Ticket"))
	if err != nil {
		w.WriteHeader(409)
		return
	}
	root := childRoot(a.files.Config, preview)
	switch r.URL.Path {
	case "/input":
		m := in.Metadata
		if m == nil || m.Size < 0 || m.Size > executor.MaxBytes {
			w.WriteHeader(409)
			return
		}
		var f *os.File
		if in.Child {
			f, err = executor.OpenChild(root, m.SHA256, m.Size)
		} else {
			f, err = a.files.OpenVerified(m.SHA256, m.Size)
		}
		if err != nil {
			w.WriteHeader(409)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Length", strconv.FormatInt(m.Size, 10))
		_, _ = io.Copy(w, f)
		return
	case "/complete":
		// Streaming and filesystem synchronization intentionally hold no SQL
		// locks. CompleteStep fences this attempt again after materialization.
		out, err := executor.ReceiveStep(r.Body, root, in, attempt)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		if err = queue.CompleteStep(ctx, a.pool, claim, out); err != nil {
			w.WriteHeader(409)
			return
		}
	}
	w.WriteHeader(204)
}

// ReconcileArtifacts audits both stores. An orphan is not authority to delete
// an object. A crashed dispatcher may have linked bytes before SQL commit.
func ReconcileArtifacts(ctx context.Context, db *pgxpool.Pool, cfg ingest.Config, stale time.Duration) (ingest.Report, error) {
	var report ingest.Report
	before := time.Now().Add(-stale)
	for _, preview := range []bool{false, true} {
		root := childRoot(cfg, preview)
		rows, err := db.Query(ctx, `SELECT DISTINCT a.sha256,a.size FROM artifacts a
            JOIN executions e ON e.id=a.run_id WHERE e.preview=$1 AND a.depth>0`, preview)
		if err != nil {
			return report, err
		}
		refs := map[string]int64{}
		for rows.Next() {
			var key string
			var size int64
			if err = rows.Scan(&key, &size); err != nil {
				rows.Close()
				return report, err
			}
			refs[key] = size
		}
		if err = rows.Err(); err != nil {
			return report, err
		}
		result, err := executor.ReconcileChildren(root, refs, before, nil)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return report, err
			}
			for key := range refs {
				result.Missing = append(result.Missing, key)
			}
		}
		prefix := "children/" + filepath.Base(root) + "/"
		for _, k := range result.Missing {
			report.Missing = append(report.Missing, prefix+k)
		}
		for _, k := range result.Corrupt {
			report.Corrupt = append(report.Corrupt, prefix+k)
		}
		for _, k := range result.Unused {
			report.Orphans = append(report.Orphans, prefix+k)
		}
	}
	items, err := os.ReadDir(filepath.Dir(childRoot(cfg, false)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return report, err
	}
	for _, d := range items {
		if !strings.HasPrefix(d.Name(), ".step-") {
			continue
		}
		info, err := d.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return report, err
		}
		if info.ModTime().Before(before) {
			report.StaleTemps = append(report.StaleTemps, "children/"+d.Name())
		}
	}
	return report, nil
}

func AuditChildren(ctx context.Context, db *pgxpool.Pool, cfg ingest.Config) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		report, err := ReconcileArtifacts(ctx, db, cfg, time.Hour)
		if ctx.Err() != nil {
			return
		}
		if err != nil || report.Dirty() {
			log.Print("child storage needs attention, run ./afr reconcile")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
