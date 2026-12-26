package executor

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChildReferences(t *testing.T) {
	root := t.TempDir()
	put := func(val string) string {
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(val)))
		if err := os.WriteFile(filepath.Join(root, key), []byte(val), 0600); err != nil {
			t.Fatal(err)
		}
		return key
	}
	keep, live, stale := put("abc"), put("leased"), put("old")
	file, err := OpenChild(root, keep, 3)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(data) != "abc" {
		t.Fatal(string(data))
	}
	if _, err = OpenChild(root, "../"+keep, 3); err == nil {
		t.Fatal("untrusted path")
	}
	if err = os.WriteFile(filepath.Join(root, keep), []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := ReconcileChildren(root, map[string]int64{keep: 3, "absent": 1}, time.Now().Add(time.Hour), func(s string) (bool, error) { return s == live, nil })
	if err != nil || len(report.Corrupt) != 1 || len(report.Missing) != 1 || len(report.Unused) != 1 || report.Unused[0] != stale {
		t.Fatal(report, err)
	}
	if _, err = os.Stat(filepath.Join(root, live)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, stale)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
