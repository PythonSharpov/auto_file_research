"""Read-only integrity report. Run with ingestion paused for a stable snapshot."""

import argparse
import hashlib
import json
import stat
import time
from pathlib import Path

from sqlalchemy import select

from .config import settings
from .db import Session
from .models import File
from .storage import object_path


def _raise(error: OSError) -> None:
    raise error


def _directory_exists(path: Path) -> bool:
    try:
        info = path.lstat()
    except FileNotFoundError:
        return False
    if not stat.S_ISDIR(info.st_mode):
        raise OSError("Unexpected storage directory type")
    return True


def inspect_store(stale_seconds: int = 3600) -> dict[str, list[str]]:
    if stale_seconds < 0:
        raise ValueError("stale_seconds must be non-negative")
    cutoff = time.time() - stale_seconds
    report: dict[str, list[str]] = {"stale_temps": [], "orphans": [], "missing": [], "corrupt": []}
    tmp = settings.store / "tmp"
    if _directory_exists(tmp):
        for path in tmp.iterdir():
            if path.suffix == ".part" and path.lstat().st_mtime <= cutoff:
                report["stale_temps"].append(path.name)
    with Session() as session:
        missing = set(session.scalars(select(File.sha256)))
    objects = settings.store / "objects"
    if _directory_exists(objects):
        for parent, _, names in objects.walk(on_error=_raise, follow_symlinks=False):
            for name in names:
                path = parent / name
                try:
                    canonical = object_path(name)
                except ValueError:
                    report["corrupt"].append(name)
                    continue
                if path != canonical or not stat.S_ISREG(path.lstat().st_mode):
                    report["corrupt"].append(name)
                    continue
                if name in missing:
                    missing.remove(name)
                else:
                    report["orphans"].append(name)
                with path.open("rb") as stream:
                    if hashlib.file_digest(stream, "sha256").hexdigest() != name:
                        report["corrupt"].append(name)
    report["missing"].extend(missing)
    return {key: sorted(items) for key, items in report.items()}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--stale-seconds", type=int, default=3600)
    args = parser.parse_args()
    if args.stale_seconds < 0:
        parser.error("--stale-seconds must be non-negative")
    report = inspect_store(args.stale_seconds)
    print(json.dumps(report, indent=2))
    return int(any(report.values()))


if __name__ == "__main__":
    raise SystemExit(main())
