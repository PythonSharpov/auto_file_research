package ingest

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"unicode"
	"unicode/utf8"
)

const headerLimit = 64 * 1024

type inspector struct {
	prefix []byte
	tail   []byte
	binary bool
}

// feed retains a bounded prefix and at most one incomplete UTF-8 rune.
// Even after the prefix fills, text classification covers the entire stream.
func (in *inspector) feed(data []byte) {
	in.prefix = append(in.prefix, data[:min(len(data), headerLimit-len(in.prefix))]...)
	if in.binary {
		return
	}
	if len(in.tail) > 0 {
		for len(data) > 0 && !utf8.FullRune(in.tail) {
			in.tail = append(in.tail, data[0])
			data = data[1:]
		}
		if !utf8.FullRune(in.tail) {
			return
		}
		if !validText(in.tail) {
			in.binary = true
			return
		}
		in.tail = in.tail[:0]
	}
	for len(data) > 0 {
		if len(data) < utf8.UTFMax && !utf8.FullRune(data) {
			in.tail = append(in.tail, data...)
			return
		}
		r, n := utf8.DecodeRune(data)
		if !textRune(r, n) {
			in.binary = true
			return
		}
		data = data[n:]
	}
}

func validText(p []byte) bool {
	r, n := utf8.DecodeRune(p)
	return textRune(r, n)
}

func textRune(r rune, n int) bool {
	return !(r == utf8.RuneError && n == 1) && (!unicode.IsControl(r) || r == '\t' || r == '\n' || r == '\r' || r == '\f')
}

type fields map[string]any

type inspection struct {
	format  string
	header  fields
	status  string
	warning string
}

var mimeByFormat = map[string]string{
	"PNG": "image/png", "PDF": "application/pdf", "ZIP": "application/zip",
	"PE": "application/vnd.microsoft.portable-executable", "ELF": "application/x-elf",
	"UTF-8": "text/plain", "EMPTY": "application/x-empty", "UNKNOWN": "application/octet-stream",
}

func ok(format string, h fields) inspection  { return inspection{format, h, "ok", ""} }
func invalid(format, code string) inspection { return inspection{format, fields{}, "invalid", code} }
func truncated(format string, h fields) inspection {
	return inspection{format, h, "incomplete", "truncated_header"}
}

func (in *inspector) finish(size int64) inspection {
	p := in.prefix
	switch {
	case len(p) == 0:
		return inspection{"EMPTY", fields{}, "empty", ""}
	case bytes.HasPrefix(p, []byte("\x89PNG")):
		if len(p) < 16 {
			return truncated("PNG", fields{})
		}
		if string(p[:16]) != "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR" {
			return invalid("PNG", "invalid_png_ihdr")
		}
		if len(p) < 33 {
			return truncated("PNG", fields{})
		}
		w, h := binary.BigEndian.Uint32(p[16:]), binary.BigEndian.Uint32(p[20:])
		if w == 0 || h == 0 || w >= 1<<31 || h >= 1<<31 {
			return invalid("PNG", "invalid_png_dimensions")
		}
		return ok("PNG", fields{"chunk": "IHDR", "width": w, "height": h})
	case bytes.HasPrefix(p, []byte("%PDF")):
		if len(p) < 8 {
			return truncated("PDF", fields{})
		}
		if p[4] != '-' || p[5] < '0' || p[5] > '9' || p[6] != '.' || p[7] < '0' || p[7] > '9' {
			return invalid("PDF", "invalid_pdf_version")
		}
		return ok("PDF", fields{"version": string(p[5:8])})
	case len(p) >= 4 && (string(p[:4]) == "PK\x03\x04" || string(p[:4]) == "PK\x05\x06" || string(p[:4]) == "PK\x07\x08"):
		return inspectZIP(p, size)
	case bytes.HasPrefix(p, []byte("MZ")):
		return inspectPE(p, size)
	case bytes.HasPrefix(p, []byte("\x7fELF")):
		if len(p) < 16 {
			return truncated("ELF", fields{})
		}
		if (p[4] != 1 && p[4] != 2) || (p[5] != 1 && p[5] != 2) {
			return invalid("ELF", "invalid_elf_ident")
		}
		h := fields{"class": int(p[4]) * 32, "endianness": []string{"", "little", "big"}[p[5]]}
		if len(p) < 52 || (p[4] == 2 && len(p) < 64) {
			return truncated("ELF", h)
		}
		return ok("ELF", h)
	case !in.binary && len(in.tail) == 0:
		return ok("UTF-8", fields{"encoding": "utf-8"})
	default:
		return inspection{"UNKNOWN", fields{}, "unknown", ""}
	}
}

func inspectZIP(p []byte, size int64) inspection {
	h := fields{"signature": hex.EncodeToString(p[:4])}
	le := binary.LittleEndian
	switch p[2] {
	case 5:
		if len(p) < 22 || size < 22+int64(le.Uint16(p[20:])) {
			return truncated("ZIP", h)
		}
		h["entries"] = 0
		return ok("ZIP", h)
	case 7:
		return inspection{"ZIP", h, "incomplete", "split_zip"}
	}
	if len(p) < 30 {
		return truncated("ZIP", h)
	}
	flags := le.Uint16(p[6:])
	nameLen, extraLen := le.Uint16(p[26:]), le.Uint16(p[28:])
	h["flags"], h["method"] = flags, le.Uint16(p[8:])
	h["filename_length"], h["extra_length"] = nameLen, extraLen
	if flags&8 == 0 { // Otherwise a data descriptor follows the file.
		h["compressed_size"], h["uncompressed_size"] = le.Uint32(p[18:]), le.Uint32(p[22:])
	}
	if size < 30+int64(nameLen)+int64(extraLen) {
		return truncated("ZIP", h)
	}
	return ok("ZIP", h)
}

func inspectPE(p []byte, size int64) inspection {
	if len(p) < 64 {
		return truncated("PE", fields{})
	}
	offset := int64(binary.LittleEndian.Uint32(p[60:]))
	if offset < 64 {
		return invalid("PE", "invalid_pe_offset")
	}
	h := fields{"pe_offset": offset}
	if offset+24 > size {
		return truncated("PE", h)
	}
	if offset+24 > int64(len(p)) {
		return inspection{"PE", h, "incomplete", "header_limit"}
	}
	if string(p[offset:offset+4]) != "PE\x00\x00" {
		return invalid("PE", "invalid_pe_signature")
	}
	machine := binary.LittleEndian.Uint16(p[offset+4:])
	arch := map[uint16]string{0x14c: "x86", 0x8664: "x86_64", 0xaa64: "arm64", 0x1c4: "arm"}[machine]
	if arch == "" {
		arch = "unknown"
	}
	h["machine"], h["architecture"] = machine, arch
	return ok("PE", h)
}
