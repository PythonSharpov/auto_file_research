"""Stage on the object volume, then link into the content-addressed namespace."""

import hashlib
import os
import re
import stat
from dataclasses import dataclass
from pathlib import Path
from tempfile import NamedTemporaryFile
from typing import BinaryIO

from .config import settings
from .formats import Inspector

CHUNK_SIZE = 64 * 1024


class Rejected(Exception):
    def __init__(self, code: str) -> None:
        self.code = code
        super().__init__(code)


@dataclass(frozen=True)
class Staged:
    sha256: str
    sha1: str
    md5: str
    size: int
    format: str
    mime: str
    header: dict
    parse_status: str
    warning: str | None
    temp: Path


def validate_name(name: str) -> None:
    if (
        not name
        or len(name) > 255
        or name.strip() in {"", ".", ".."}
        or re.search(r"[/\\:\x00-\x1f\x7f-\x9f\ud800-\udfff]", name)
    ):
        raise Rejected("invalid_name")


def object_path(sha256: str) -> Path:
    if not re.fullmatch(r"[a-f0-9]{64}", sha256):
        raise ValueError("Invalid SHA-256")
    return settings.store / "objects" / sha256[:2] / sha256[2:4] / sha256


def _sync_dir(path: Path) -> None:
    if os.name == "posix":
        fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


def _directory(path: Path) -> None:
    try:
        path.mkdir(mode=0o700)
    except FileExistsError:
        if not stat.S_ISDIR(path.lstat().st_mode):
            raise Rejected("object_conflict") from None
    else:
        _sync_dir(path.parent)


def stage(stream: BinaryIO, name: str) -> Staged:
    validate_name(name)
    sha256 = hashlib.sha256()
    sha1 = hashlib.sha1(usedforsecurity=False)
    md5 = hashlib.md5(usedforsecurity=False)
    size = 0
    inspector = Inspector()
    settings.store.mkdir(parents=True, exist_ok=True)
    tmp = settings.store / "tmp"
    _directory(tmp)
    out = NamedTemporaryFile(dir=tmp, suffix=".part", delete=False)
    path = Path(out.name)
    try:
        with out:
            while chunk := stream.read(CHUNK_SIZE):
                size += len(chunk)
                if size > settings.max_file_bytes:
                    raise Rejected("file_too_large")
                sha256.update(chunk)
                sha1.update(chunk)
                md5.update(chunk)
                inspector.feed(chunk)
                out.write(chunk)
            out.flush()
            os.fsync(out.fileno())
        result = inspector.finish()
        return Staged(
            sha256=sha256.hexdigest(),
            sha1=sha1.hexdigest(),
            md5=md5.hexdigest(),
            size=size,
            format=result.format,
            mime=result.mime,
            header=result.header,
            parse_status=result.parse_status,
            warning=result.warning,
            temp=path,
        )
    except BaseException:
        path.unlink(missing_ok=True)
        raise


def discard(staged: Staged) -> None:
    staged.temp.unlink(missing_ok=True)


def _same_contents(dest: Path, staged: Staged) -> bool:
    meta = dest.lstat()
    if not stat.S_ISREG(meta.st_mode) or meta.st_size != staged.size:
        return False
    with dest.open("rb") as existing, staged.temp.open("rb") as incoming:
        while chunk := incoming.read(CHUNK_SIZE):
            if existing.read(len(chunk)) != chunk:
                return False
        return not existing.read(1)


def publish(staged: Staged) -> None:
    """Atomic no-clobber publication. Never roll back an object after a DB error."""
    dest = object_path(staged.sha256)
    try:
        for directory in (dest.parents[2], dest.parents[1], dest.parent):
            _directory(directory)
        try:
            os.link(staged.temp, dest)
        except FileExistsError:
            if not _same_contents(dest, staged):
                raise Rejected("object_conflict") from None
        _sync_dir(dest.parent)
    finally:
        discard(staged)
