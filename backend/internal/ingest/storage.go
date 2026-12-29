// Package ingest owns registration, content-addressed originals and the inbox.
package ingest

import (
	"bytes"
	"context"
	"crypto/md5"  // Legacy lookup metadata only.
	"crypto/sha1" // Legacy lookup metadata only.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	Store, ChildStore, Inbox, WatchMode string
	MaxFileBytes, MaxBatchBytes         int64
	MaxFiles                            int
	WatchInterval                       time.Duration
}

type Service struct {
	DB     *pgxpool.Pool
	Config Config
}

func validName(s string) bool {
	switch strings.TrimSpace(s) {
	case "", ".", "..":
		return false
	}
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= 255 &&
		!strings.ContainsAny(s, "/\\:") && strings.IndexFunc(s, unicode.IsControl) == -1
}

var hashName = regexp.MustCompile("^[0-9a-f]{64}$")

func (s Service) objectPath(sha string) (string, error) {
	if !hashName.MatchString(sha) {
		return "", os.ErrInvalid
	}
	return filepath.Join(s.Config.Store, "objects", sha[:2], sha[2:4], sha), nil
}

type staged struct {
	name, path, digest, sha1, md5 string
	size                          int64
	rejection                     string
	inspection
}

func (f staged) discard() {
	if f.path != "" {
		_ = os.Remove(f.path)
	}
}

var errConflict = errors.New("object_conflict")

func ensureDir(dir string) error {
	err := os.Mkdir(dir, 0700)
	if errors.Is(err, os.ErrExist) {
		st, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return errConflict
		}
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

func (s Service) temporary() (*os.File, error) {
	if err := os.MkdirAll(s.Config.Store, 0700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(s.Config.Store, "tmp")
	if err := ensureDir(tmp); err != nil {
		return nil, err
	}
	return os.CreateTemp(tmp, "*.part")
}

// stage also consumes rejected multipart entries, so their original raw names,
// content and positions participate in the request fingerprint.
func (s Service) stage(ctx context.Context, r io.Reader, name string) (f staged, err error) {
	f.name = name
	var tmp *os.File
	if !validName(name) {
		f.name = "Без имени"
		f.rejection = "invalid_name"
	} else {
		tmp, err = s.temporary()
		if err != nil {
			f.rejection = "storage_error"
		} else {
			f.path = tmp.Name()
			defer func() {
				if tmp != nil {
					_ = tmp.Close()
				}
				if err != nil || f.rejection != "" {
					f.discard()
				}
			}()
		}
	}
	sum, legacy1, legacy2 := sha256.New(), sha1.New(), md5.New()
	var parser inspector
	buf := make([]byte, headerLimit)
	for {
		if err := ctx.Err(); err != nil {
			return f, err
		}
		n, readErr := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			f.size += int64(n)
			sum.Write(data)
			if f.rejection == "" {
				if f.size > s.Config.MaxFileBytes {
					f.rejection = "file_too_large"
				} else {
					legacy1.Write(data)
					legacy2.Write(data)
					parser.feed(data)
					if _, e := tmp.Write(data); e != nil {
						f.rejection = "storage_error"
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return f, readErr
		}
	}
	f.digest = hex.EncodeToString(sum.Sum(nil))
	if f.rejection != "" {
		return f, nil
	}
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	tmp = nil
	if syncErr != nil || closeErr != nil {
		f.rejection = "storage_error"
		return f, nil
	}
	f.sha1 = hex.EncodeToString(legacy1.Sum(nil))
	f.md5 = hex.EncodeToString(legacy2.Sum(nil))
	f.inspection = parser.finish(f.size)
	return f, nil
}

// Never replace an already published object. A transaction rollback may leave
// an orphan, but deleting it would risk removing a concurrent upload's file.
func (s Service) publish(f staged) error {
	dest, err := s.objectPath(f.digest)
	if err != nil {
		return err
	}
	dir := s.Config.Store
	for _, component := range []string{"objects", f.digest[:2], f.digest[2:4]} {
		dir = filepath.Join(dir, component)
		if err := ensureDir(dir); err != nil {
			return err
		}
	}
	if err := os.Link(f.path, dest); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := sameContents(dest, f); err != nil {
			return err
		}
	}
	return syncDir(dir)
}

func openRegular(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errConflict
	}
	f, err := openRead(path)
	if err != nil {
		return nil, err
	}
	current, err := f.Stat()
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(before, current) {
		_ = f.Close()
		return nil, errConflict
	}
	return f, nil
}

func sameContents(path string, staged staged) error {
	existing, err := openRegular(path)
	if err != nil {
		return err
	}
	defer existing.Close()
	info, err := existing.Stat()
	if err != nil {
		return err
	}
	if info.Size() != staged.size {
		return errConflict
	}
	incoming, err := os.Open(staged.path)
	if err != nil {
		return err
	}
	defer incoming.Close()
	a, b := make([]byte, headerLimit), make([]byte, headerLimit)
	for {
		n, readErr := incoming.Read(a)
		if n > 0 {
			if _, err := io.ReadFull(existing, b[:n]); err != nil || !bytes.Equal(a[:n], b[:n]) {
				return errConflict
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if n, e := existing.Read(b[:1]); n != 0 || e != io.EOF {
		return errConflict
	}
	return nil
}

// OpenVerified returns a read-only handle at offset zero. The caller must
// have authorized access to the DB record before calling and close the handle.
func (s Service) OpenVerified(sha string, size int64) (*os.File, error) {
	missing := &Problem{409, "missing_original", "Ошибка целостности оригинала. Запустите сверку."}
	path, err := s.objectPath(sha)
	if err != nil {
		return nil, missing
	}
	// Reject unexpected intermediate links even if they resolve inside the store.
	for dir := filepath.Dir(path); dir != filepath.Clean(s.Config.Store); dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || dir == filepath.Dir(dir) {
			return nil, missing
		}
	}
	f, err := openRegular(path)
	if err != nil {
		return nil, missing
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, missing
	}
	if st.Size() != size {
		f.Close()
		return nil, &Problem{409, "corrupt_original", "Размер оригинала изменился. Запустите сверку."}
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != sha {
		f.Close()
		return nil, &Problem{409, "corrupt_original", "Хеш оригинала изменился. Запустите сверку."}
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
