package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func encodeStep(t *testing.T, dir, kind string, out Output) []byte {
	t.Helper()
	stream, err := StepReply(dir, kind, out)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	data, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestStepTransfer(t *testing.T) {
	// Two occurrences, only the second emitted. Derivable metadata must not
	// be trusted, even if an old runner computed it differently.
	dir := t.TempDir()
	for i := range 2 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("part%d", i)), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const key = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	payload := fmt.Appendf(nil, `{"schema":"ArtifactBatch/v1","mode":"replace","result":{"kind":"json","value":false},"items":[
        {"ordinal":0,"slot":"part0","label":"../example","size":3,"sha256":"%s","depth":1,"format":"ZIP","emit":false},
        {"ordinal":1,"slot":"part1","label":"../example","size":3,"sha256":"%s","parent_slot":"part0","emit":true}
    ]}`, key, key)
	out := Output{Schema: Schema, Attempt: 7, Payload: payload}
	data := encodeStep(t, dir, "action", out)
	in := Input{Kind: "action", Budget: Budget{Depth: 3}}
	base := t.TempDir()
	root := filepath.Join(base, "runs")
	corrupt := bytes.Clone(data)
	corrupt[len(corrupt)-1] = 'd'
	for i, b := range [][]byte{corrupt, data[:3], data[:5], data[:len(data)-1], append(bytes.Clone(data), 1), {255, 255, 255, 255}} {
		if _, err := ReceiveStep(bytes.NewReader(b), root, in, 7); err == nil {
			t.Fatalf("invalid reply %d accepted", i)
		}
	}
	if _, err := ReceiveStep(bytes.NewReader(data), root, in, 8); err == nil {
		t.Fatal("mismatched attempt")
	}
	if _, err := ReceiveStep(bytes.NewReader(data), root, Input{Kind: "action", Budget: Budget{Depth: 4}}, 7); err == nil {
		t.Fatal("depth")
	}
	if files, err := os.ReadDir(base); err != nil || len(files) != 0 {
		t.Fatal("partial publication", files, err)
	}
	for range 2 {
		received, err := ReceiveStep(bytes.NewReader(data), root, in, 7)
		if err != nil {
			t.Fatal(err)
		}
		var b VerifiedBatch
		if err := Decode(received.Payload, &b); err != nil || len(b.Items) != 2 {
			t.Fatal(b, err)
		}
		if b.Items[0].Depth != 4 || b.Items[1].Depth != 5 || b.Items[1].Parent != "part0" || b.Items[0].Emit || !b.Items[1].Emit || b.Items[0].Format != "UTF-8" || b.Items[1].MD5 != "900150983cd24fb0d6963f7d28e17f72" || string(b.Result.Value) != "false" {
			t.Fatal(b)
		}
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 1 || files[0].Name() != key {
		t.Fatal(files, err)
	}
	if f, err := OpenChild(filepath.Join(base, "previews"), key, 3); err == nil {
		f.Close()
		t.Fatal("cross-namespace read")
	}
	alias := filepath.Join(base, "link")
	if os.Symlink(root, alias) == nil {
		if f, err := OpenChild(alias, key, 3); err == nil {
			f.Close()
			t.Fatal("followed directory link")
		}
		if _, err := ReceiveStep(bytes.NewReader(data), alias, in, 7); err == nil {
			t.Fatal("wrote through directory link")
		}
	}
	if err := os.WriteFile(filepath.Join(root, key), []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReceiveStep(bytes.NewReader(data), root, in, 7); err == nil {
		t.Fatal("reused corrupt object")
	}
}

func TestNoAttachmentsOnConditionOrError(t *testing.T) {
	for _, out := range []Output{
		{Schema: Schema, Attempt: 1, Payload: json.RawMessage(`{"route":"Match","value":true}`)},
		{Schema: Schema, Attempt: 1, Error: "timeout"},
	} {
		raw := encodeStep(t, t.TempDir(), "condition", out)
		in := Input{Kind: "condition"}
		if _, err := ReceiveStep(bytes.NewReader(raw), t.TempDir(), in, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := ReceiveStep(bytes.NewReader(append(raw, 1)), t.TempDir(), in, 1); err == nil {
			t.Fatal("accepted child")
		}
	}
}
