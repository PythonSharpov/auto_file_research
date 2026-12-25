package ingest

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func inspect(p []byte) inspection {
	var parser inspector
	parser.feed(p)
	return parser.finish(int64(len(p)))
}

func TestFormats(t *testing.T) {
	// G05: no test fixture requires file execution or decompression.
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x02\x00\x00\x00\x03"), make([]byte, 9)...)
	pe := make([]byte, 88)
	copy(pe, "MZ")
	binary.LittleEndian.PutUint32(pe[60:], 64)
	copy(pe[64:], "PE\x00\x00\x64\x86")
	shortPE := append([]byte(nil), pe[:64]...)
	binary.LittleEndian.PutUint32(shortPE[60:], 0xffffffff)
	largePE := append(shortPE[:64:64], make([]byte, headerLimit)...)
	binary.LittleEndian.PutUint32(largePE[60:], headerLimit)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.CreateHeader(&zip.FileHeader{Name: "a.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		data                    []byte
		format, status, warning string
		key, value              string
	}{
		{png, "PNG", "ok", "", "width", "2"},
		{png, "PNG", "ok", "", "height", "3"},
		{png[:8], "PNG", "incomplete", "truncated_header", "", ""},
		{bytes.Replace(png, []byte("IHDR"), []byte("IDAT"), 1), "PNG", "invalid", "invalid_png_ihdr", "", ""},
		{append(png[:16:16], make([]byte, 17)...), "PNG", "invalid", "invalid_png_dimensions", "", ""},
		{[]byte("%PDF-1.7\n"), "PDF", "ok", "", "version", "1.7"},
		{[]byte("%PDF-xyz\n"), "PDF", "invalid", "invalid_pdf_version", "", ""},
		{[]byte("%PDF-"), "PDF", "incomplete", "truncated_header", "", ""},
		{archive.Bytes(), "ZIP", "ok", "", "filename_length", "5"},
		{archive.Bytes()[:31], "ZIP", "incomplete", "truncated_header", "", ""},
		{append([]byte("PK\x05\x06"), make([]byte, 18)...), "ZIP", "ok", "", "entries", "0"},
		{[]byte("PK\x07\x08"), "ZIP", "incomplete", "split_zip", "", ""},
		{[]byte("PK\x03\x04"), "ZIP", "incomplete", "truncated_header", "", ""},
		{pe, "PE", "ok", "", "architecture", "x86_64"},
		{shortPE, "PE", "incomplete", "truncated_header", "", ""},
		{largePE, "PE", "incomplete", "header_limit", "", ""},
		{bytes.Replace(pe, []byte("PE"), []byte("NO"), 1), "PE", "invalid", "invalid_pe_signature", "", ""},
		{append([]byte("MZ"), make([]byte, 62)...), "PE", "invalid", "invalid_pe_offset", "", ""},
		{[]byte("MZ"), "PE", "incomplete", "truncated_header", "", ""},
		{append([]byte("\x7fELF\x01\x01"), make([]byte, 46)...), "ELF", "ok", "", "class", "32"},
		{append([]byte("\x7fELF\x02\x02"), make([]byte, 58)...), "ELF", "ok", "", "endianness", "big"},
		{append([]byte("\x7fELF"), make([]byte, 60)...), "ELF", "invalid", "invalid_elf_ident", "", ""},
		{[]byte("\x7fELF"), "ELF", "incomplete", "truncated_header", "", ""},
		{[]byte("пример\n"), "UTF-8", "ok", "", "encoding", "utf-8"},
		{[]byte("abc\xd0"), "UNKNOWN", "unknown", "", "", ""},
		{[]byte("abc\x00"), "UNKNOWN", "unknown", "", "", ""},
		{[]byte("\xff"), "UNKNOWN", "unknown", "", "", ""},
		{nil, "EMPTY", "empty", "", "", ""},
	} {
		got := inspect(c.data)
		if got.format != c.format || got.status != c.status || got.warning != c.warning ||
			(c.key != "" && fmt.Sprint(got.header[c.key]) != c.value) || mimeByFormat[got.format] == "" {
			t.Errorf("case %d: %+v", i, got)
		}
	}
}

func TestUTF8AcrossBlocks(t *testing.T) {
	for _, suffix := range []string{"Б", "🗄", "�", "\x00", "\x80", "\xd0", "а\x00", "а\u0081"} {
		var in inspector
		in.feed(bytes.Repeat([]byte("a"), headerLimit))
		for i := 0; i < len(suffix); i++ {
			in.feed([]byte{suffix[i]})
		}
		want := "UNKNOWN"
		if suffix == "Б" || suffix == "🗄" || suffix == "�" {
			want = "UTF-8"
		}
		result := in.finish(int64(headerLimit + len(suffix)))
		if len(in.prefix) != headerLimit || result.format != want {
			t.Error(suffix, result)
		}
	}
}

func TestPathsAndDigests(t *testing.T) {
	s := Service{Config: Config{Store: t.TempDir(), MaxFileBytes: 3}}
	for _, name := range []string{"", ".", "..", "  ", "../x", "/tmp/file", "a\\b", "C:x", "a\x00b", "a\nb", strings.Repeat("x", 256)} {
		if validName(name) {
			t.Errorf("accepted %q", name)
		}
		if _, err := s.objectPath(name); err == nil {
			t.Errorf("accepted hash %q", name)
		}
	}
	f, err := s.stage(t.Context(), strings.NewReader("abc"), "example.exe")
	if err != nil {
		t.Fatal(err)
	}
	const abc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	dest, err := s.objectPath(f.digest)
	if err != nil || f.size != 3 || f.digest != abc || f.sha1 != "a9993e364706816aba3e25717850c26c9cd0d89d" ||
		f.md5 != "900150983cd24fb0d6963f7d28e17f72" || f.format != "UTF-8" ||
		dest != filepath.Join(s.Config.Store, "objects", "ba", "78", abc) {
		t.Fatalf("%+v %s %v", f, dest, err)
	}
	var wg sync.WaitGroup
	// Stage every candidate independently to exercise hard-link publication races.
	for range 8 {
		wg.Go(func() {
			candidate, err := s.stage(t.Context(), strings.NewReader("abc"), "x")
			if err != nil {
				t.Error(err)
				return
			}
			defer candidate.discard()
			if err = s.publish(candidate); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err = os.WriteFile(dest, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.publish(f); !errors.Is(err, errConflict) {
		t.Error(err)
	}
	f.discard()
	if data, err := os.ReadFile(dest); err != nil || string(data) != "bad" {
		t.Fatal(string(data), err)
	}
	assertNoTemps(t, s)
}
