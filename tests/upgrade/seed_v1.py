"""Run with the frozen PR #1 Python package on an EMPTY, disposable 0001 database."""
import os
from io import BytesIO
from datetime import datetime, timedelta, timezone

from sqlalchemy import select, func
from starlette.datastructures import UploadFile

from afr import ingest, worker
from afr.config import settings
from afr.db import Session
from afr.models import File, WatchEntry, Login
from afr.watcher import Watcher


def main():
    if os.getenv("AFR_TESTING") != "1":
        raise RuntimeError("Only for an isolated test database")
    with Session.begin() as db:
        if db.scalar(select(func.count()).select_from(File)) or any(settings.inbox.iterdir()):
            raise RuntimeError("The test database and inbox must be empty")
        db.add(Login(digest="0" * 64, expires_at=datetime.now(timezone.utc) + timedelta(hours=1)))

    def part(name, data=b"abc"):
        return UploadFile(BytesIO(data), filename=name)

    batch = ingest.accept_uploads(
        [part("demo.txt"), part("дубль.txt"), part("../invalid")], "web", "legacy-key"
    )
    assert [i["status"] for i in batch["items"]] == ["new", "duplicate", "rejected"]
    assert worker.run_one()
    (settings.inbox / "from-folder.txt").write_bytes(b"abc")
    watcher = Watcher()
    watcher.scan()
    watcher.scan()
    with Session.begin() as db:
        assert db.get(WatchEntry, "from-folder.txt") is not None
        ingest.reanalyze(db, batch["items"][0]["sha256"], "legacy-repeat")
    assert worker.claim()
    ingest.accept_uploads([part("waiting.txt", b"xyz")], "rest", "legacy-waiting")
    print("0001 fixture ready: 2 files, 3 runs, 2 jobs, 1 watcher entry")


if __name__ == "__main__":
    main()
