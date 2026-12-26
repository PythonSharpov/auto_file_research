package executor

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"
)

// Each namespace is one real directory immediately below the configured
// volume. In particular a preview may not follow a link to the run store.
func checkNamespace(root string) error {
	st, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return ErrInvalid
	}
	return nil
}

// OpenChild takes only a trusted content binding. Callers must resolve it from
// the active operation and artifact, never directly from a public request.
func OpenChild(root, key string, size int64) (*os.File, error) {
	if !objectKey.MatchString(key) || size < 0 || size > MaxBytes {
		return nil, ErrInvalid
	}
	if err := checkNamespace(root); err != nil {
		return nil, err
	}
	path := filepath.Join(root, key)
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() != size {
		return nil, ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !os.SameFile(st, before) {
		f.Close()
		return nil, ErrInvalid
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	if err != nil || n != size || fmt.Sprintf("%x", h.Sum(nil)) != key {
		f.Close()
		return nil, ErrInvalid
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func syncObjects(root string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(root)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

type ObjectReport struct{ Missing, Corrupt, Unused []string }

// ReconcileChildren checks a snapshot of committed references. Deletion is
// restricted to old unreferenced objects, with a second, live lease lookup.
// Pass nil for a read-only audit. The caller serializes garbage collection
// with publication for this namespace.
func ReconcileChildren(root string, refs map[string]int64, before time.Time, leased func(string) (bool, error)) (ObjectReport, error) {
	var report ObjectReport
	if err := checkNamespace(root); err != nil {
		return report, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return report, err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		key := e.Name()
		if !objectKey.MatchString(key) || !e.Type().IsRegular() {
			report.Corrupt = append(report.Corrupt, key)
			continue
		}
		seen[key] = true
		if size, ok := refs[key]; ok {
			f, err := OpenChild(root, key, size)
			if err != nil {
				report.Corrupt = append(report.Corrupt, key)
			} else {
				f.Close()
			}
			continue
		}
		st, err := e.Info()
		if err != nil {
			return report, err
		}
		if !st.ModTime().Before(before) {
			continue
		}
		if leased != nil {
			live, err := leased(key)
			if err != nil {
				return report, err
			}
			if live {
				continue
			}
			if err = os.Remove(filepath.Join(root, key)); err != nil {
				return report, err
			}
		}
		report.Unused = append(report.Unused, key)
	}
	for key := range refs {
		if !seen[key] {
			report.Missing = append(report.Missing, key)
		}
	}
	slices.Sort(report.Missing)
	return report, nil
}
