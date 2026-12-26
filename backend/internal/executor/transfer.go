package executor

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
)

const maxEnvelope = 2 << 20

func isAction(kind string) bool {
	return kind == "action" || kind == "zip" || kind == "zip_recursive"
}

type reply struct {
	io.Reader
	parts []*os.File
}

func (r *reply) Close() error {
	var err error
	for _, f := range r.parts {
		err = errors.Join(err, f.Close())
	}
	return err
}

// StepReply streams one bounded JSON envelope, then each slot in manifest
// order. Never derive filenames from the labels or slot strings.
func StepReply(dir, kind string, out Output) (io.ReadCloser, error) {
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > maxEnvelope {
		return nil, ErrInvalid
	}
	readers := []io.Reader{bytes.NewReader(binary.BigEndian.AppendUint32(nil, uint32(len(raw)))), bytes.NewReader(raw)}
	r := &reply{}
	if out.Error == "" && isAction(kind) {
		var b VerifiedBatch
		if Decode(out.Payload, &b) != nil || len(b.Items) > MaxItems {
			return nil, ErrInvalid
		}
		for i := range b.Items {
			part, err := os.Open(filepath.Join(dir, fmt.Sprintf("part%d", i)))
			if err != nil {
				r.Close()
				return nil, err
			}
			r.parts = append(r.parts, part)
			readers = append(readers, part)
		}
	}
	r.Reader = io.MultiReader(readers...)
	return r, nil
}

// ReceiveStep validates a complete /complete request after authentication.
// Stage on the destination volume, never in the archive of original files.
// Recompute the enriched manifest rather than trusting remote metadata.
func ReceiveStep(src io.Reader, root string, in Input, attempt int) (Output, error) {
	var out Output
	var n uint32
	if binary.Read(src, binary.BigEndian, &n) != nil || n == 0 || n > maxEnvelope {
		return out, ErrInvalid
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(src, data); err != nil || json.Unmarshal(data, &out) != nil ||
		out.Attempt != attempt || out.Schema != Schema || out.Duration < 0 || len(out.Logs) > MaxLog ||
		len(out.Payload) > MaxResult || len(out.Error) > 80 || (out.Error == "") == (len(out.Payload) == 0) {
		return out, ErrInvalid
	}
	if out.Error != "" || !isAction(in.Kind) {
		return out, requireEOF(src)
	}
	var verified VerifiedBatch
	var b Batch
	// Strip the derived fields by decoding into the raw batch contract.
	if Decode(out.Payload, &verified) != nil || json.Unmarshal(out.Payload, &b) != nil ||
		len(b.Items) > MaxItems || !in.Budget.Valid() || len(b.Items)+in.Budget.Count > MaxItems {
		return out, ErrInvalid
	}
	var dir string
	if len(b.Items) > 0 {
		if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
			return out, err
		}
		var err error
		dir, err = os.MkdirTemp(filepath.Dir(root), ".step-")
		if err != nil {
			return out, err
		}
		defer os.RemoveAll(dir)
	}
	remaining := MaxBytes - in.Budget.Bytes
	children := make([]ingest.Child, 0, len(b.Items))
	for i, item := range b.Items {
		if item.Size == nil || *item.Size < 0 || *item.Size > remaining {
			return out, ErrInvalid
		}
		path := filepath.Join(dir, fmt.Sprintf("part%d", i))
		child, err := receiveChild(src, path, *item.Size)
		if err != nil {
			return out, err
		}
		if child.Size != *item.Size || child.SHA256 != item.SHA {
			return out, ErrInvalid
		}
		remaining -= child.Size
		children = append(children, child)
	}
	if err := requireEOF(src); err != nil {
		return out, err
	}
	manifest, err := json.Marshal(b)
	if err != nil {
		return out, err
	}
	out.Payload, err = VerifyBatch(manifest, children, in.Budget)
	if err == nil && len(children) > 0 {
		err = Publish(dir, root, children)
	}
	return out, err
}

func requireEOF(r io.Reader) error {
	var extra [1]byte
	if n, err := io.ReadFull(r, extra[:]); n != 0 || err != io.EOF {
		return ErrInvalid
	}
	return nil
}

func receiveChild(src io.Reader, path string, size int64) (ingest.Child, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ingest.Child{}, err
	}
	child, err := ingest.DescribeChild(f, io.LimitReader(src, size))
	if err == nil {
		err = f.Sync()
	}
	return child, errors.Join(err, f.Close())
}
