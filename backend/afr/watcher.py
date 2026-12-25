"""Poll a read-only inbox. Journal only completed, committed observations."""

import hashlib
import logging
import os
import stat
import time
from itertools import batched
from pathlib import Path

from sqlalchemy import select, text
from sqlalchemy.exc import SQLAlchemyError

from .config import settings
from .db import Session, heartbeat
from .ingest import register
from .models import WatchEntry
from .storage import Rejected, Staged, discard, stage, validate_name

log = logging.getLogger(__name__)


def _fingerprint(info: os.stat_result) -> str:
    # On Windows lstat() may report creation time in st_ctime, whereas fstat()
    # reports metadata change time. Comparing those stalls every edited input.
    changed = info.st_ctime_ns if os.name == "posix" else None
    data = (info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, changed)
    return hashlib.sha256(repr(data).encode("ascii")).hexdigest()


def _regular(info: os.stat_result) -> bool:
    return stat.S_ISREG(info.st_mode) and info.st_nlink == 1


def _ready(path: Path, info: os.stat_result) -> bool:
    if settings.watch_mode == "stable":
        return True
    try:
        marker = path.with_name(path.name + ".ready").lstat()
    except FileNotFoundError:
        return False
    return _regular(marker) and marker.st_mtime_ns >= info.st_mtime_ns


def _read_unchanged(path: Path, fingerprint: str) -> Staged | None:
    # O_NONBLOCK also avoids blocking on a FIFO swapped in between stat and open.
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    flags |= getattr(os, "O_BINARY", 0)
    with os.fdopen(os.open(path, flags), "rb") as stream:
        before = os.fstat(stream.fileno())
        if not _regular(before) or _fingerprint(before) != fingerprint:
            return None
        staged = stage(stream, path.name)
        try:
            after = path.lstat()
            if (
                _regular(after)
                and _fingerprint(after) == fingerprint
                and _fingerprint(os.fstat(stream.fileno())) == fingerprint
                and _ready(path, after)
            ):
                return staged
        except BaseException:
            discard(staged)
            raise
        discard(staged)
        return None


def _record(path: Path, fingerprint: str) -> str:
    staged = _read_unchanged(path, fingerprint)
    if staged is None:
        return "pending"
    try:
        with Session.begin() as session:
            # Serialize two watchers of the same name even if there is no row yet.
            session.execute(
                text("SELECT pg_advisory_xact_lock(hashtext(:name))"), {"name": path.name}
            )
            previous = session.get(WatchEntry, path.name)
            if previous and previous.fingerprint == fingerprint:
                return "unchanged"
            current = path.lstat()
            if (
                not _regular(current)
                or _fingerprint(current) != fingerprint
                or not _ready(path, current)
            ):
                return "pending"
            batch = register(session, staged, path.name, channel="watcher")
            item = batch["items"][0]
            if item["status"] == "rejected":
                raise Rejected(item["error_code"])
            if previous is None:
                previous = WatchEntry(name=path.name)
                session.add(previous)
            previous.fingerprint = fingerprint
            previous.batch_id = batch["batch_id"]
            previous.sha256 = staged.sha256
            return item["status"]
    finally:
        discard(staged)


def _error(detail: dict, name: str, code: str) -> None:
    detail["failed"] += 1
    if len(detail["errors"]) < 10:
        safe_name = name.encode("utf-8", errors="replace").decode("utf-8")
        detail["errors"].append({"name": safe_name, "code": code})


class Watcher:
    def __init__(self) -> None:
        self._previous: dict[str, str] = {}

    def scan(self) -> dict:
        detail = {
            "mode": settings.watch_mode,
            "scanned": 0,
            "accepted": 0,
            "duplicates": 0,
            "pending": 0,
            "failed": 0,
            "errors": [],
        }
        current: dict[str, str] = {}
        try:
            with os.scandir(settings.inbox) as entries:
                for entry in entries:
                    name = entry.name
                    if name.startswith((".", "~$")) or name.endswith((".part", ".ready", ".tmp")):
                        continue
                    try:
                        # On Windows DirEntry.stat() may report zero device, inode and link count.
                        info = os.stat(entry.path, follow_symlinks=False)
                        if not _regular(info):
                            continue
                        validate_name(name)
                        detail["scanned"] += 1
                        if _ready(Path(entry.path), info):
                            current[name] = _fingerprint(info)
                        else:
                            detail["pending"] += 1
                    except Rejected as exc:
                        _error(detail, name, exc.code)
                    except OSError:
                        _error(detail, name, "stat_failed")
        except OSError:
            _error(detail, "", "inbox_unavailable")
            self._previous.clear()
            return detail

        for names in batched(current, 256):
            with Session() as session:
                rows = session.scalars(select(WatchEntry).where(WatchEntry.name.in_(names)))
                known = {row.name: row.fingerprint for row in rows}
            for name in names:
                fingerprint = current[name]
                if known.get(name) == fingerprint:
                    continue
                if settings.watch_mode == "stable" and self._previous.get(name) != fingerprint:
                    detail["pending"] += 1
                    continue
                try:
                    status = _record(settings.inbox / name, fingerprint)
                    detail["accepted"] += int(status in {"new", "duplicate"})
                    detail["duplicates"] += int(status == "duplicate")
                    detail["pending"] += int(status == "pending")
                except Rejected as exc:
                    _error(detail, name, exc.code)
                except PermissionError:
                    _error(detail, name, "permission_denied")
                except OSError:
                    _error(detail, name, "io_error")
        self._previous = current
        return detail


def main() -> None:
    watcher = Watcher()
    while True:
        try:
            detail = watcher.scan()
            heartbeat("watcher", detail)
        except SQLAlchemyError:
            # Do not log statement parameters or paths. The old journal remains valid.
            log.warning("watcher database unavailable, will retry")
        time.sleep(settings.watch_seconds)


if __name__ == "__main__":
    main()
