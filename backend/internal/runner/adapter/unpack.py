"""Bounded depth-first ZIP walker. Names are display labels only."""
import io
import pathlib
import stat
import struct
import zipfile
import zlib

from afr_sdk import ArtifactBatch, BudgetLimit


def read_entry(archive, item, remaining):
    # ZipExtFile can stop at an understated uncompressed size. Check the
    # actual decompressor output with a hard cap, including the final byte.
    fp = archive.fp
    fp.seek(item.header_offset)
    head = struct.unpack("<4s5H3I2H", fp.read(30))
    if head[0] != b"PK\x03\x04" or head[2] != item.flag_bits or head[3] != item.compress_type:
        raise ValueError()
    if not item.flag_bits & 8 and head[6:9] != (item.CRC, item.compress_size, item.file_size):
        raise ValueError()
    name = fp.read(head[9]).decode("utf8" if item.flag_bits & 2048 else "cp437")
    if name != item.orig_filename or item.flag_bits & (1 | 32 | 64):
        raise ValueError()
    fp.seek(head[10], 1)
    if fp.tell() + item.compress_size > archive.start_dir:
        raise ValueError()
    if item.file_size > remaining:
        raise BudgetLimit()
    if item.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED):
        raise ValueError()
    decoder = zlib.decompressobj(-15) if item.compress_type else None
    data = io.BytesIO()
    crc = 0
    left = item.compress_size
    while left:
        block = fp.read(min(65536, left))
        if not block:
            raise ValueError()
        left -= len(block)
        while block:
            piece = decoder.decompress(block, min(65536, remaining + 1)) if decoder else block
            block = decoder.unconsumed_tail if decoder else b""
            if len(piece) > remaining:
                raise BudgetLimit()
            remaining -= len(piece)
            crc = zlib.crc32(piece, crc)
            data.write(piece)
            if decoder and decoder.unused_data:
                raise ValueError()
    if (decoder and not decoder.eof) or crc != item.CRC or data.tell() != item.file_size:
        raise ValueError()
    data.seek(0)
    return data


def unpack(sample, recursive):
    batch = ArtifactBatch({})
    stack = []

    def push(stream, parent):
        archive = zipfile.ZipFile(stream)
        if len(archive.filelist) > 100:
            raise BudgetLimit()
        stack.append((archive, iter(archive.filelist), parent))

    push(sample, None)
    while stack:
        archive, entries, parent = stack[-1]
        item = next(entries, None)
        if item is None:
            archive.close()
            stack.pop()
            continue
        name = item.orig_filename
        path = pathlib.PureWindowsPath(name)
        kind = stat.S_IFMT(item.external_attr >> 16)
        allowed = stat.S_IFDIR if item.is_dir() else stat.S_IFREG
        if (not name or "\x00" in name or path.anchor or ".." in path.parts or ":" in name
                or kind not in (0, allowed) or item.external_attr & 0x400):
            raise ValueError()
        if not item.is_dir() and (batch.depths[parent] >= 5 or len(batch.items) >= batch.capacity):
            raise BudgetLimit()
        data = read_entry(archive, item, batch.remaining)
        if item.is_dir():
            if item.file_size:
                raise ValueError()
            continue
        nested = recursive and data.read(4) in (b"PK\x03\x04", b"PK\x05\x06")
        data.seek(0)
        slot = batch.add(data, name, parent, not nested)
        if nested:
            data.seek(0)
            push(data, slot)
    batch.value["entries"] = len(batch.items)
    return batch
