package ingest

import (
	"fmt"
	"os"
	"syscall"
)

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func openRead(path string) (*os.File, error) {
	// O_NONBLOCK prevents waiting on a FIFO swapped in after lstat.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func fileStamp(path string, file *os.File, info os.FileInfo) (string, error) {
	st := info.Sys().(*syscall.Stat_t)
	if st.Nlink != 1 {
		return "", nil
	}
	// The old Python watcher hashes repr((dev, ino, size, mtime_ns, ctime_ns)).
	return fmt.Sprintf("(%d, %d, %d, %d, %d)", st.Dev, st.Ino, st.Size, st.Mtim.Nano(), st.Ctim.Nano()), nil
}
