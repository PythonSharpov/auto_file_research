"""Independent, inert acceptance corpus. Run from tests with python -m acceptance.samples."""
import hashlib
import io
import json
from pathlib import Path
import struct
import zipfile
import zlib

A, B, C = b"DEMO_ALPHA", b"DEMO_OMEGA", b"DEMO_ALPHA DEMO_BETA"
ALPHA = 'rule DemoAlpha { strings: $a = "DEMO_ALPHA" condition: $a }'
BETA = 'rule DemoBeta { strings: $b = "DEMO_BETA" condition: $b }'


def chunk(tag, data):
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data))


# Six black RGB pixels, three filter bytes and an uncompressed DEFLATE block.
pixels = bytes(21)
D = (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 3, 8, 2, 0, 0, 0))
     + chunk(b"IDAT", b"\x78\x01\x01\x15\x00\xea\xff" + pixels + struct.pack(">I", zlib.adler32(pixels)))
     + chunk(b"IEND", b""))


def archive(entries):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_STORED) as z:
        for name, data in entries:
            info = zipfile.ZipInfo(name, (2025, 1, 1, 12, 0, 0))
            info.create_system = 3
            info.external_attr = 0o100644 << 16
            z.writestr(info, data)
    return buf.getvalue()


Z = archive([("left/a.txt", b"abc"), ("right/a.txt", b"abc")])
NESTED = archive([("inner.zip", Z)])
EMPTY_ZIP = archive([])
SAMPLES = {
    "A.txt": (A, "UTF-8"), "copy.txt": (A, "UTF-8"), "B.txt": (B, "UTF-8"),
    "C.txt": (C, "UTF-8"), "D.txt": (D, "PNG"), "short.txt": (D[:8], "PNG"),
    "empty.bin": (b"", "EMPTY"), "Z.zip": (Z, "ZIP"), "nested.zip": (NESTED, "ZIP"),
    "empty.zip": (EMPTY_ZIP, "ZIP"), "alpha.yar": (ALPHA.encode(), "UTF-8"),
    "beta.yar": (BETA.encode(), "UTF-8"),
}


def manifest():
    return {
        name: dict(size=len(data), format=fmt, **{
            alg: hashlib.new(alg, data, usedforsecurity=False).hexdigest()
            for alg in ("md5", "sha1", "sha256")
        }) for name, (data, fmt) in SAMPLES.items()
    }


if __name__ == "__main__":
    print(json.dumps(manifest(), indent=2, sort_keys=True))
