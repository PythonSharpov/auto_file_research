package ingest

import (
	"crypto/md5" // lookup metadata, never used for identity
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"io"
)

type Child struct {
	Size   int64          `json:"size"`
	SHA256 string         `json:"sha256"`
	SHA1   string         `json:"sha1"`
	MD5    string         `json:"md5"`
	Format string         `json:"format"`
	Header map[string]any `json:"header"`
}
type inspectWriter struct{ inspector }

func (w *inspectWriter) Write(p []byte) (int, error) { w.feed(p); return len(p), nil }

// DescribeChild uses the same bounded header parser as original ingestion.
func DescribeChild(dst io.Writer, src io.Reader) (Child, error) {
	a, b, c := sha256.New(), sha1.New(), md5.New()
	var w inspectWriter
	n, err := io.Copy(io.MultiWriter(dst, a, b, c, &w), src)
	meta := w.finish(n)
	return Child{n, fmt.Sprintf("%x", a.Sum(nil)), fmt.Sprintf("%x", b.Sum(nil)), fmt.Sprintf("%x", c.Sum(nil)), meta.format, meta.header}, err
}
