package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

type watcher struct {
	Service
	previous map[string]string
}

type failure struct {
	Name string `json:"name"`
	Code string `json:"code"`
}

type scanStats struct {
	Mode       string    `json:"mode"`
	Scanned    int       `json:"scanned"`
	Accepted   int       `json:"accepted"`
	Duplicates int       `json:"duplicates"`
	Pending    int       `json:"pending"`
	Failed     int       `json:"failed"`
	Errors     []failure `json:"errors"`
}

func (d *scanStats) fail(name, code string) {
	d.Failed++
	if len(d.Errors) < 10 {
		d.Errors = append(d.Errors, failure{name, code})
	}
}

func (s Service) Watch(ctx context.Context) error {
	w := watcher{Service: s}
	for ctx.Err() == nil {
		detail, err := w.scan(ctx)
		if err == nil {
			_, err = s.DB.Exec(ctx, `INSERT INTO heartbeats(service,detail,last_seen) VALUES ('watcher',$1,clock_timestamp())
     ON CONFLICT(service) DO UPDATE SET detail=EXCLUDED.detail,last_seen=EXCLUDED.last_seen`, detail)
		}
		if err != nil && ctx.Err() == nil {
			log.Print("watcher database unavailable, will retry")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.Config.WatchInterval):
		}
	}
	return nil
}

// An empty fingerprint means the path is not a single-link regular file.
func fingerprint(path string, file *os.File) (string, os.FileInfo, error) {
	var st os.FileInfo
	var err error
	if file == nil {
		st, err = os.Lstat(path)
	} else {
		st, err = file.Stat()
	}
	if err != nil {
		return "", nil, err
	}
	if !st.Mode().IsRegular() {
		return "", st, nil
	}
	raw, err := fileStamp(path, file, st)
	if err != nil || raw == "" {
		return "", st, err
	}
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:]), st, nil
}

func (w *watcher) ready(path string, info os.FileInfo) (bool, error) {
	if w.Config.WatchMode == "stable" {
		return true, nil
	}
	fp, marker, err := fingerprint(path+".ready", nil)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return fp != "" && !marker.ModTime().Before(info.ModTime()), nil
}

func skipInbox(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$") ||
		strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".ready")
}

func (w *watcher) scan(ctx context.Context) (scanStats, error) {
	d := scanStats{Mode: w.Config.WatchMode, Errors: []failure{}}
	entries, err := os.ReadDir(w.Config.Inbox)
	if err != nil {
		d.fail("", "inbox_unavailable")
		w.previous = nil
		return d, nil
	}
	current := map[string]string{}
	var names []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return d, err
		}
		name := entry.Name()
		if skipInbox(name) {
			continue
		}
		path := filepath.Join(w.Config.Inbox, name)
		fp, info, err := fingerprint(path, nil)
		if err != nil {
			d.fail(name, "stat_failed")
			continue
		}
		if fp == "" {
			continue
		}
		if !validName(name) {
			d.fail("Без имени", "invalid_name")
			continue
		}
		d.Scanned++
		ready, err := w.ready(path, info)
		if err != nil {
			d.fail(name, "stat_failed")
			continue
		}
		if !ready {
			d.Pending++
			continue
		}
		current[name] = fp
		names = append(names, name)
	}
	for len(names) > 0 {
		block := names[:min(256, len(names))]
		names = names[len(block):]
		rows, err := w.DB.Query(ctx, `SELECT name,fingerprint FROM watch_entries WHERE name=ANY($1::varchar[])`, block)
		if err != nil {
			return d, err
		}
		known := map[string]string{}
		for rows.Next() {
			var name, fp string
			if err := rows.Scan(&name, &fp); err != nil {
				rows.Close()
				return d, err
			}
			known[name] = fp
		}
		if err := rows.Err(); err != nil {
			return d, err
		}
		for _, name := range block {
			fp := current[name]
			if known[name] == fp {
				continue
			}
			if w.Config.WatchMode == "stable" && w.previous[name] != fp {
				d.Pending++
				continue
			}
			status, err := w.record(ctx, name, fp)
			if err != nil {
				return d, err
			}
			switch status {
			case "new":
				d.Accepted++
			case "duplicate":
				d.Accepted++
				d.Duplicates++
			case "pending":
				d.Pending++
			case "unchanged":
			default:
				d.fail(name, status)
			}
		}
	}
	w.previous = current
	return d, nil
}

func (w *watcher) unchanged(path, fp string) bool {
	current, st, err := fingerprint(path, nil)
	if err != nil || current != fp {
		return false
	}
	ready, err := w.ready(path, st)
	return err == nil && ready
}

func (w *watcher) readInput(ctx context.Context, path, name, fp string) (staged, error) {
	file, err := openRegular(path)
	if err != nil {
		return staged{}, err
	}
	defer file.Close()
	before, info, err := fingerprint(path, file)
	if err != nil || before != fp {
		return staged{rejection: "pending"}, nil
	}
	if info.Size() > w.Config.MaxFileBytes {
		return staged{rejection: "file_too_large"}, nil
	}
	// Never chase a file that grows during the read.
	f, err := w.stage(ctx, io.LimitReader(file, info.Size()+1), name)
	if err != nil {
		return staged{}, err
	}
	after, _, err := fingerprint(path, file)
	if err != nil || after != fp || f.size != info.Size() || !w.unchanged(path, fp) {
		f.rejection = "pending"
	}
	return f, nil
}

func (w *watcher) record(ctx context.Context, name, fp string) (string, error) {
	path := filepath.Join(w.Config.Inbox, name)
	f, err := w.readInput(ctx, path, name, fp)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "permission_denied", nil
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errConflict) {
			return "pending", nil
		}
		return "io_error", nil
	}
	defer f.discard()
	if f.rejection != "" {
		return f.rejection, nil
	}

	tx, err := w.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// Same name is serialized even before the first journal entry exists.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1)::bigint)", name); err != nil {
		return "", err
	}
	var known bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM watch_entries WHERE name=$1 AND fingerprint=$2)`, name, fp).Scan(&known); err != nil {
		return "", err
	}
	if known {
		return "unchanged", nil
	}
	if !w.unchanged(path, fp) {
		return "pending", nil
	}

	const watcherID = "00000000-0000-0000-0000-000000000001"
	batch, err := w.register(ctx, tx, watcherID, "watcher", "", "", uuid.NewString(), []staged{f})
	if err != nil {
		return "", err
	}
	receipt := batch.Items[0]
	if receipt.ErrorCode != nil {
		return *receipt.ErrorCode, nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO watch_entries(name,fingerprint,batch_id,sha256) VALUES ($1,$2,$3,$4)
  ON CONFLICT(name) DO UPDATE SET fingerprint=EXCLUDED.fingerprint,batch_id=EXCLUDED.batch_id,
  sha256=EXCLUDED.sha256,updated_at=now()`, name, fp, batch.BatchID, f.digest)
	if err != nil {
		return "", err
	}
	return receipt.Status, tx.Commit(ctx)
}
