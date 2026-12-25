"""Bounded header inspection. Never follow offsets outside the saved prefix."""

import codecs
import re
import struct
from dataclasses import dataclass

HEADER_LIMIT = 64 * 1024
PNG = b"\x89PNG\r\n\x1a\n"
MIME = {
    "PNG": "image/png",
    "PDF": "application/pdf",
    "ZIP": "application/zip",
    "PE": "application/vnd.microsoft.portable-executable",
    "ELF": "application/x-elf",
    "UTF-8": "text/plain",
    "EMPTY": "application/x-empty",
    "UNKNOWN": "application/octet-stream",
}


@dataclass(frozen=True)
class Inspection:
    format: str
    header: dict
    parse_status: str = "ok"
    warning: str | None = None

    @property
    def mime(self) -> str:
        return MIME[self.format]


class Inspector:
    """Keep only the header, but verify UTF-8 across every chunk boundary."""

    def __init__(self) -> None:
        self._prefix = bytearray()
        self._decoder = codecs.getincrementaldecoder("utf-8")()
        self._is_text = True
        self._size = 0

    def feed(self, chunk: bytes) -> None:
        self._size += len(chunk)
        self._prefix.extend(chunk[: HEADER_LIMIT - len(self._prefix)])
        if self._is_text:
            try:
                decoded = self._decoder.decode(chunk)
                self._is_text = not re.search(r"[\x00-\x08\x0b\x0e-\x1f\x7f-\x9f]", decoded)
            except UnicodeDecodeError:
                self._is_text = False

    def finish(self) -> Inspection:
        if self._is_text:
            try:
                self._decoder.decode(b"", final=True)
            except UnicodeDecodeError:
                self._is_text = False
        data = bytes(self._prefix)
        if not data:
            return Inspection("EMPTY", {}, "empty")
        if data.startswith(PNG[:4]):
            return _png(data)
        if data.startswith(b"%PDF"):
            if len(data) < 8:
                return _incomplete("PDF")
            if not re.match(rb"%PDF-[0-9]\.[0-9]", data):
                return Inspection("PDF", {}, "invalid", "invalid_pdf_version")
            return Inspection("PDF", {"version": data[5:8].decode("ascii")})
        if data.startswith((b"PK\x03\x04", b"PK\x05\x06", b"PK\x07\x08")):
            return _zip(data, self._size)
        if data.startswith(b"MZ"):
            return _pe(data, self._size)
        if data.startswith(b"\x7fELF"):
            return _elf(data)
        if self._is_text:
            return Inspection("UTF-8", {"encoding": "utf-8"})
        return Inspection("UNKNOWN", {}, "unknown")


def _incomplete(fmt: str, **fields) -> Inspection:
    return Inspection(fmt, fields, "incomplete", "truncated_header")


def _png(data: bytes) -> Inspection:
    if len(data) < 16:
        return _incomplete("PNG")
    if not data.startswith(PNG + b"\x00\x00\x00\rIHDR"):
        return Inspection("PNG", {}, "invalid", "invalid_png_ihdr")
    if len(data) < 33:  # Signature, IHDR length/type, 13 data bytes and CRC.
        return _incomplete("PNG")
    width, height = struct.unpack_from(">II", data, 16)
    if not (0 < width < 2**31 and 0 < height < 2**31):
        return Inspection("PNG", {}, "invalid", "invalid_png_dimensions")
    return Inspection("PNG", {"chunk": "IHDR", "width": width, "height": height})


def _zip(data: bytes, size: int) -> Inspection:
    signature = data[:4].hex()
    if data[2] == 5:  # End of central directory in an empty archive.
        if size < 22 or size < 22 + int.from_bytes(data[20:22], "little"):
            return _incomplete("ZIP", signature=signature)
        return Inspection("ZIP", {"signature": signature, "entries": 0})
    if data[2] == 7:
        return Inspection("ZIP", {"signature": signature}, "incomplete", "split_zip")
    if len(data) < 30:
        return _incomplete("ZIP", signature=signature)
    flags, method = struct.unpack_from("<HH", data, 6)
    packed, unpacked, name_len, extra_len = struct.unpack_from("<IIHH", data, 18)
    fields = {
        "signature": signature,
        "flags": flags,
        "method": method,
        "filename_length": name_len,
        "extra_length": extra_len,
    }
    if not flags & 8:  # Sizes may instead follow the member in a data descriptor.
        fields.update(compressed_size=packed, uncompressed_size=unpacked)
    if size < 30 + name_len + extra_len:
        return _incomplete("ZIP", **fields)
    return Inspection("ZIP", fields)


def _pe(data: bytes, size: int) -> Inspection:
    if len(data) < 64:
        return _incomplete("PE")
    offset = struct.unpack_from("<I", data, 60)[0]
    if offset < 64:
        return Inspection("PE", {}, "invalid", "invalid_pe_offset")
    if offset + 24 > size:
        return _incomplete("PE", pe_offset=offset)
    if offset + 24 > HEADER_LIMIT:
        return Inspection("PE", {"pe_offset": offset}, "incomplete", "header_limit")
    if data[offset : offset + 4] != b"PE\x00\x00":
        return Inspection("PE", {}, "invalid", "invalid_pe_signature")
    machine = struct.unpack_from("<H", data, offset + 4)[0]
    names = {0x14C: "x86", 0x8664: "x86_64", 0xAA64: "arm64", 0x1C4: "arm"}
    return Inspection(
        "PE",
        {"pe_offset": offset, "machine": machine, "architecture": names.get(machine, "unknown")},
    )


def _elf(data: bytes) -> Inspection:
    if len(data) < 16:
        return _incomplete("ELF")
    if data[4] not in (1, 2) or data[5] not in (1, 2):
        return Inspection("ELF", {}, "invalid", "invalid_elf_ident")
    bits = 32 * data[4]
    fields = {"class": bits, "endianness": "little" if data[5] == 1 else "big"}
    if len(data) < (52 if bits == 32 else 64):
        return _incomplete("ELF", **fields)
    return Inspection("ELF", fields)
