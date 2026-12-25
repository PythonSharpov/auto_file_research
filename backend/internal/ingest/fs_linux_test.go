package ingest

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The legacy Python 0001 journal hashes str((dev, ino, size, mtime_ns, ctime_ns)).
func TestLegacyFingerprintAndSpecialFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	writeInput(t, path, "abc")
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	v := st.Sys().(*syscall.Stat_t)
	legacy := fmt.Sprintf("(%d, %d, 3, %d, %d)", v.Dev, v.Ino, st.ModTime().UnixNano(), v.Ctim.Sec*1e9+v.Ctim.Nsec)
	got, err := fileStamp(path, nil, st)
	if err != nil || legacy != got {
		t.Fatal(legacy, got, err)
	}
	if err := syscall.Mkfifo(path+".fifo", 0600); err != nil {
		t.Fatal(err)
	}
	if stamp, _, err := fingerprint(path+".fifo", nil); err != nil || stamp != "" {
		t.Fatal(stamp, err)
	}
	if _, err = openRegular(path + ".fifo"); err == nil {
		t.Fatal("accepted FIFO")
	}
}
