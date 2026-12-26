package executor

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
)

type Item struct {
	Ordinal *int   `json:"ordinal"`
	Slot    string `json:"slot"`
	Parent  string `json:"parent_slot,omitempty"`
	Emit    *bool  `json:"emit,omitempty"`
	Label   string `json:"label"`
	Size    *int64 `json:"size"`
	SHA     string `json:"sha256"`
}
type Value struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}
type Batch struct {
	Schema string `json:"schema"`
	Mode   string `json:"mode"`
	Result Value  `json:"result"`
	Items  []Item `json:"items"`
}

// VerifiedBatch is the enriched manifest. Only the trusted receiver creates
// the authoritative hashes, depth, header and format from actual bytes.
type VerifiedBatch struct {
	Schema string         `json:"schema"`
	Mode   string         `json:"mode"`
	Result Value          `json:"result"`
	Items  []VerifiedItem `json:"items"`
}
type VerifiedItem struct {
	Ordinal int    `json:"ordinal"`
	Slot    string `json:"slot"`
	Parent  string `json:"parent_slot,omitempty"`
	Emit    bool   `json:"emit"`
	Label   string `json:"label"`
	Depth   int    `json:"depth"`
	Metadata
}
type FrameResult struct {
	Error   string          `json:"error_code"`
	Line    int             `json:"line,omitempty"`
	RuleID  string          `json:"rule_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

func frame(r io.Reader) (byte, int64, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, 0, ErrInvalid
	}
	return head[0], int64(binary.BigEndian.Uint32(head[1:])), nil
}

type stream struct {
	io.Reader
	remaining, budget int64
}

func (s *stream) Read(p []byte) (int, error) {
	if s.remaining == 0 {
		k, n, err := frame(s.Reader)
		if err != nil {
			return 0, err
		}
		if k == 'E' && n == 0 {
			return 0, io.EOF
		}
		if k != 'D' || n < 1 || n > 65536 {
			return 0, ErrInvalid
		}
		s.remaining = n
	}
	if s.remaining > s.budget {
		return 0, ErrLimit
	}
	n, err := io.ReadFull(s.Reader, p[:min(int64(len(p)), s.remaining)])
	if err != nil {
		return 0, ErrInvalid
	}
	s.remaining -= int64(n)
	s.budget -= int64(n)
	return n, nil
}

// ReadFrames stages only generated names. The caller owns a private directory
// for this attempt and removes it on every exit, including cancellation.
func ReadFrames(r io.Reader, dir string, used Budget) (FrameResult, []ingest.Child, error) {
	var result FrameResult
	if !used.Valid() {
		return result, nil, ErrLimit
	}
	var children []ingest.Child
	for {
		k, n, err := frame(r)
		if err != nil {
			return result, nil, err
		}
		if k == 'J' {
			if n > MaxResult {
				return result, nil, ErrManifestLimit
			}
			raw := make([]byte, n)
			if _, err = io.ReadFull(r, raw); err != nil || Decode(raw, &result) != nil {
				return result, nil, ErrInvalid
			}
			if n, err := io.ReadFull(r, make([]byte, 1)); n != 0 || err != io.EOF {
				return result, nil, ErrInvalid
			}
			return result, children, nil
		}
		if k != 'D' && k != 'E' || k == 'E' && n != 0 || k == 'D' && (n < 1 || n > 65536) {
			return result, nil, ErrInvalid
		}
		if len(children)+used.Count >= MaxItems {
			return result, nil, ErrLimit
		}
		f, err := os.CreateTemp(dir, ".slot-")
		if err != nil {
			return result, nil, err
		}
		var src io.Reader = &stream{r, n, MaxBytes - used.Bytes}
		if k == 'E' {
			src = strings.NewReader("")
		}
		child, err := ingest.DescribeChild(f, src)
		if err == nil {
			err = f.Sync()
		}
		closed := f.Close()
		if err != nil {
			return result, nil, err
		}
		if closed != nil {
			return result, nil, closed
		}
		used.Bytes += child.Size
		children = append(children, child)
		if err = os.Rename(f.Name(), filepath.Join(dir, fmt.Sprintf("part%d", len(children)-1))); err != nil {
			return result, nil, err
		}
	}
}

// VerifyBatch performs all checks before the object store sees any data.
func VerifyBatch(raw json.RawMessage, children []ingest.Child, used Budget) (json.RawMessage, error) {
	var b Batch
	if Decode(raw, &b) != nil || b.Schema != "ArtifactBatch/v1" || b.Items == nil ||
		len(b.Items) != len(children) || !(b.Mode == "replace" || b.Mode == "keep" && len(children) == 0) || !ValidValue(b.Result.Kind, b.Result.Value) {
		return nil, ErrInvalid
	}
	if !used.Valid() || len(children)+used.Count > MaxItems {
		return nil, ErrLimit
	}
	depths := map[string]int{"": used.Depth}
	items := make([]map[string]any, 0, len(children))
	for i, x := range b.Items {
		c := children[i]
		depth, ok := depths[x.Parent]
		if !ok || x.Ordinal == nil || *x.Ordinal != i || x.Slot != fmt.Sprintf("part%d", i) || x.Size == nil || *x.Size != c.Size || x.SHA != c.SHA256 ||
			x.Label == "" || len(x.Label) > 1024 || strings.IndexFunc(x.Label, unicode.IsControl) >= 0 {
			return nil, ErrInvalid
		}
		if depth >= MaxDepth || c.Size < 0 || c.Size > MaxBytes-used.Bytes {
			return nil, ErrLimit
		}
		depths[x.Slot] = depth + 1
		used.Bytes += c.Size
		m := map[string]any{"ordinal": i, "slot": x.Slot, "label": x.Label, "emit": x.Emit == nil || *x.Emit, "depth": depth + 1,
			"size": c.Size, "sha256": c.SHA256, "sha1": c.SHA1, "md5": c.MD5, "format": c.Format, "header": c.Header}
		if x.Parent != "" {
			m["parent_slot"] = x.Parent
		}
		items = append(items, m)
	}
	out, err := json.Marshal(map[string]any{"schema": b.Schema, "mode": b.Mode, "result": b.Result, "items": items})
	if len(out) > MaxResult {
		return nil, ErrManifestLimit
	}
	return out, err
}

// Publish links only complete, verified files on the same filesystem.
// Object keys are derived from bytes, never labels, paths or manifest fields.
func Publish(dir, root string, children []ingest.Child) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	if err := checkNamespace(root); err != nil {
		return err
	}
	for i, c := range children {
		if !objectKey.MatchString(c.SHA256) {
			return ErrInvalid
		}
		src := filepath.Join(dir, fmt.Sprintf("part%d", i))
		dst := filepath.Join(root, c.SHA256)
		if err := os.Link(src, dst); err != nil {
			if !os.IsExist(err) {
				return err
			}
			f, err := OpenChild(root, c.SHA256, c.Size)
			if err != nil {
				return err
			}
			f.Close()
		}
	}
	if err := syncObjects(root); err != nil {
		return err
	}
	return syncObjects(filepath.Dir(root))
}

var objectKey = regexp.MustCompile("^[a-f0-9]{64}$")
