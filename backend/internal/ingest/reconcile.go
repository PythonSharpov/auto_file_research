package ingest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Report struct {
	StaleTemps []string `json:"stale_temps"`
	Orphans    []string `json:"orphans"`
	Missing    []string `json:"missing"`
	Corrupt    []string `json:"corrupt"`
}

func (r Report) Dirty() bool {
	return len(r.StaleTemps)+len(r.Orphans)+len(r.Missing)+len(r.Corrupt) > 0
}

// Reconcile never deletes or repairs data. Pause ingestion for a stable report.
func (s Service) Reconcile(ctx context.Context, stale time.Duration) (Report, error) {
	report := Report{[]string{}, []string{}, []string{}, []string{}}
	if stale < 0 {
		return report, os.ErrInvalid
	}
	cutoff := time.Now().Add(-stale)
	tmp := filepath.Join(s.Config.Store, "tmp")
	if info, err := os.Lstat(tmp); err == nil {
		if !info.IsDir() {
			return report, os.ErrInvalid
		}
		entries, err := os.ReadDir(tmp)
		if err != nil {
			return report, err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".part") {
				continue
			}
			st, err := entry.Info()
			if err != nil {
				return report, err
			}
			if !st.ModTime().After(cutoff) {
				report.StaleTemps = append(report.StaleTemps, entry.Name())
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return report, err
	}
	expected := map[string]int64{}
	rows, err := s.DB.Query(ctx, "SELECT sha256,size FROM files")
	if err != nil {
		return report, err
	}
	for rows.Next() {
		var sha string
		var size int64
		if err = rows.Scan(&sha, &size); err != nil {
			rows.Close()
			return report, err
		}
		expected[sha] = size
	}
	if err = rows.Err(); err != nil {
		return report, err
	}
	root := filepath.Join(s.Config.Store, "objects")
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		sha := d.Name()
		canonical, err := s.objectPath(sha)
		if err != nil || canonical != path || !d.Type().IsRegular() {
			report.Corrupt = append(report.Corrupt, sha)
			return nil
		}
		size, exists := expected[sha]
		if exists {
			delete(expected, sha)
		} else {
			report.Orphans = append(report.Orphans, sha)
			info, err := d.Info()
			if err != nil {
				return err
			}
			size = info.Size()
		}
		file, err := s.OpenVerified(sha, size)
		if err != nil {
			report.Corrupt = append(report.Corrupt, sha)
			return nil
		}
		return file.Close()
	})
	if err != nil {
		return report, err
	}
	for sha := range expected {
		report.Missing = append(report.Missing, sha)
	}
	sort.Strings(report.Orphans)
	sort.Strings(report.Missing)
	sort.Strings(report.Corrupt)
	return report, nil
}
