package executor

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"testing"
)

func TestFrames(t *testing.T) {
	var buf bytes.Buffer
	write := func(k byte, s string) {
		buf.WriteByte(k)
		binary.Write(&buf, binary.BigEndian, uint32(len(s)))
		buf.WriteString(s)
	}
	for range 2 {
		write('D', "abc")
		write('E', "")
	}
	write('J', `{"payload":null}`)
	raw := buf.Bytes()
	dir := t.TempDir()
	_, children, err := ReadFrames(bytes.NewReader(raw), dir, Budget{Count: 98, Bytes: MaxBytes - 6})
	if err != nil || len(children) != 2 {
		t.Fatal(err)
	}
	for i := range raw {
		if _, _, err := ReadFrames(bytes.NewReader(raw[:i]), t.TempDir(), Budget{}); err == nil {
			t.Fatal(i)
		}
	}
	for _, budget := range []Budget{{Count: 99}, {Bytes: MaxBytes - 5}} {
		if _, _, err := ReadFrames(bytes.NewReader(raw), t.TempDir(), budget); err != ErrLimit {
			t.Fatal(err)
		}
	}
	manifest := func(parent string) []byte {
		return fmt.Appendf(nil, `{"schema":"ArtifactBatch/v1","mode":"replace","result":{"kind":"json","value":null},"items":[{"ordinal":0,"slot":"part0","label":"a","size":3,"sha256":"%s"},{"ordinal":1,"slot":"part1","label":"a","size":3,"sha256":"%s","parent_slot":"%s"}]}`, children[0].SHA256, children[0].SHA256, parent)
	}
	if _, err = VerifyBatch(manifest("part0"), children, Budget{Depth: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err = VerifyBatch(manifest("part0"), children, Budget{Depth: 4}); err != ErrLimit {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{manifest("part1"), bytes.ReplaceAll(manifest(""), []byte("part1"), []byte("part0")), bytes.ReplaceAll(manifest(""), []byte("size\":3"), []byte("size\":2"))} {
		if _, err = VerifyBatch(bad, children, Budget{}); err == nil {
			t.Error("accepted bad batch")
		}
	}
	root := t.TempDir()
	if err = Publish(dir, root, children); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(root)
	if len(files) != 1 {
		t.Fatal(files)
	}
}
