import io
import struct
import zipfile

import pytest

from afr.formats import HEADER_LIMIT, PNG, Inspector


def inspect_bytes(data: bytes):
    parser = Inspector()
    parser.feed(data)
    return parser.finish()


def test_png_ihdr():
    data = PNG + struct.pack(">I4sII", 13, b"IHDR", 2, 3) + bytes(9)
    result = inspect_bytes(data)
    assert result.format == "PNG"
    assert result.mime == "image/png"
    assert result.header == {"chunk": "IHDR", "width": 2, "height": 3}
    assert result.parse_status == "ok"
    assert inspect_bytes(data.replace(b"IHDR", b"IDAT")).warning == "invalid_png_ihdr"
    assert inspect_bytes(data[:16] + bytes(17)).warning == "invalid_png_dimensions"


def test_pdf_version():
    assert inspect_bytes(b"%PDF-1.7\n").header["version"] == "1.7"
    assert inspect_bytes(b"%PDF-xyz\n").parse_status == "invalid"


def test_zip_only_first_header():
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w") as archive:
        archive.writestr("a.txt", "hello")
        archive.writestr("other", "ignored")
    result = inspect_bytes(out.getvalue())
    assert result.format == "ZIP"
    assert result.header["filename_length"] == 5
    assert result.header["uncompressed_size"] == 5
    assert result.header["method"] == zipfile.ZIP_STORED
    assert inspect_bytes(out.getvalue()[:31]).warning == "truncated_header"
    assert inspect_bytes(b"PK\x05\x06" + bytes(18)).header["entries"] == 0


def test_pe_checks_offset_and_signature():
    dos = b"MZ" + bytes(58)
    data = dos + struct.pack("<I4sH", 64, b"PE\x00\x00", 0x8664) + bytes(18)
    result = inspect_bytes(data)
    assert result.format == "PE"
    assert result.header["architecture"] == "x86_64"
    assert inspect_bytes(data.replace(b"PE", b"NO")).warning == "invalid_pe_signature"
    assert inspect_bytes(dos + bytes(4)).warning == "invalid_pe_offset"
    assert inspect_bytes(dos + b"\xff" * 4).warning == "truncated_header"
    beyond_prefix = dos + struct.pack("<I", HEADER_LIMIT) + bytes(HEADER_LIMIT)
    assert inspect_bytes(beyond_prefix).warning == "header_limit"


@pytest.mark.parametrize(
    ("ident", "bits", "order"), [(b"\x01\x01", 32, "little"), (b"\x02\x02", 64, "big")]
)
def test_elf(ident, bits, order):
    result = inspect_bytes(b"\x7fELF" + ident + bytes(58))
    assert result.format == "ELF"
    assert result.header == {"class": bits, "endianness": order}
    assert inspect_bytes(b"\x7fELF" + bytes(60)).warning == "invalid_elf_ident"


@pytest.mark.parametrize("data", [PNG, b"PK\x03\x04", b"MZ", b"%PDF-", b"\x7fELF"])
def test_truncated_headers(data):
    result = inspect_bytes(data)
    assert result.parse_status == "incomplete"
    assert result.warning == "truncated_header"


def test_utf8_is_streamed_past_header_limit():
    parser = Inspector()
    parser.feed(b"a" * HEADER_LIMIT + b"\xd0")
    parser.feed(b"\x91")
    assert parser.finish().format == "UTF-8"
    assert inspect_bytes(b"x" * HEADER_LIMIT + b"\x00").format == "UNKNOWN"
    assert inspect_bytes(b"abc\xd0").format == "UNKNOWN"
    assert inspect_bytes(b"\xff").parse_status == "unknown"
    assert inspect_bytes(b"").parse_status == "empty"
