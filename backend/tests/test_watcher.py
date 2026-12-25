import hashlib
import os
import time
from concurrent.futures import ThreadPoolExecutor

import pytest
from sqlalchemy import func, select
from sqlalchemy.exc import SQLAlchemyError

from afr import watcher
from afr.config import settings
from afr.db import Session
from afr.models import Batch, File, Run, WatchEntry
from afr.reconcile import inspect_store
from afr.storage import object_path
from afr.watcher import Watcher


@pytest.fixture(autouse=True)
def inbox(monkeypatch):
    settings.inbox.mkdir(exist_ok=True, parents=True)
    monkeypatch.setattr(settings, "watch_mode", "stable")
    return settings.inbox


def count(model):
    with Session() as session:
        return session.scalar(select(func.count()).select_from(model))


def test_part_rename_restart_and_replace(inbox):
    w = Watcher()
    partial = inbox / "report.part"
    partial.write_bytes(b"a")
    assert w.scan()["scanned"] == 0
    partial.write_bytes(b"abc")
    assert w.scan()["scanned"] == 0
    final = inbox / "report"
    partial.rename(final)
    assert w.scan()["pending"] == 1
    assert w.scan()["accepted"] == 1
    assert count(Batch) == count(File) == count(Run) == 1
    assert final.read_bytes() == b"abc"
    w = Watcher()
    assert w.scan()["pending"] == w.scan()["accepted"] == 0
    assert count(Batch) == 1
    final.write_bytes(b"new content")
    assert w.scan()["pending"] == 1
    assert w.scan()["accepted"] == 1
    assert count(Batch) == count(File) == count(Run) == 2
    assert count(WatchEntry) == 1


def test_ready_requires_fresh_marker(inbox, monkeypatch):
    monkeypatch.setattr(settings, "watch_mode", "ready")
    path = inbox / "file"
    marker = inbox / "file.ready"
    path.write_bytes(b"one")
    w = Watcher()
    assert w.scan()["pending"] == 1
    marker.touch()
    assert w.scan()["accepted"] == 1
    path.write_bytes(b"next")
    past = time.time() - 300
    os.utime(marker, (past, past))
    assert w.scan()["pending"] == 1
    marker.touch()
    assert w.scan()["accepted"] == 1
    assert count(Batch) == 2
    assert path.is_file() and marker.is_file()


def test_multiple_files_and_per_item_failure(inbox, monkeypatch):
    monkeypatch.setattr(settings, "max_file_bytes", 5)
    (inbox / "a").write_bytes(b"same")
    (inbox / "b").write_bytes(b"same")
    (inbox / "big").write_bytes(b"too big")
    (inbox / ".hidden").touch()
    (inbox / "dir").mkdir()
    w = Watcher()
    assert w.scan()["pending"] == 3
    result = w.scan()
    assert result["accepted"] == 2
    assert result["duplicates"] == 1
    assert result["failed"] == 1
    assert result["errors"] == [{"name": "big", "code": "file_too_large"}]
    assert count(WatchEntry) == count(Batch) == 2
    assert count(File) == count(Run) == 1
    assert not list((settings.store / "tmp").iterdir())


def test_linked_inputs_are_not_followed(inbox):
    path = inbox / "original"
    path.write_bytes(b"private")
    os.link(path, inbox / "linked")
    if os.name == "posix":
        (inbox / "symlink").symlink_to(path)
        os.mkfifo(inbox / "pipe")
    assert Watcher().scan()["scanned"] == 0


def test_incomplete_read_and_temporary_permission_failure(inbox, monkeypatch):
    path = inbox / "data"
    path.write_bytes(b"first")
    w = Watcher()
    w.scan()
    original = watcher.stage

    def replace(stream, name):
        staged = original(stream, name)
        path.write_bytes(b"complete")
        return staged

    def fail(*args):
        raise PermissionError

    with monkeypatch.context() as patch:
        patch.setattr(watcher, "stage", replace)
        assert w.scan()["pending"] == 1
    assert not list((settings.store / "tmp").iterdir())
    assert count(Batch) == 0
    w.scan()
    with monkeypatch.context() as patch:
        patch.setattr(watcher, "stage", fail)
        assert w.scan()["errors"] == [{"name": "data", "code": "permission_denied"}]
    assert w.scan()["accepted"] == 1
    assert count(Run) == 1
    assert object_path(hashlib.sha256(b"complete").hexdigest()).read_bytes() == b"complete"


def test_simultaneous_watchers_cannot_repeat_a_batch(inbox):
    (inbox / "data").write_bytes(b"shared")
    workers = [Watcher(), Watcher()]
    for w in workers:
        w.scan()
    with ThreadPoolExecutor(max_workers=2) as executor:
        results = list(executor.map(lambda worker: worker.scan(), workers))
    assert sum(result["accepted"] for result in results) == 1
    assert count(Batch) == count(Run) == count(WatchEntry) == 1


def test_failed_commit_recovery_and_non_destructive_reconcile(inbox, monkeypatch):
    digest = hashlib.sha256(b"before").hexdigest()
    (inbox / "file").write_bytes(b"before")
    w = Watcher()
    w.scan()
    original = watcher.register

    def rollback(*args, **kwargs):
        original(*args, **kwargs)
        raise SQLAlchemyError("injected rollback after publication")

    with monkeypatch.context() as patch:
        patch.setattr(watcher, "register", rollback)
        with pytest.raises(SQLAlchemyError, match="injected"):
            w.scan()
    assert not list((settings.store / "tmp").iterdir())
    assert count(Batch) == count(Run) == count(WatchEntry) == 0
    assert inspect_store()["orphans"] == [digest]
    assert w.scan()["accepted"] == 1
    assert count(Run) == 1
    assert not any(inspect_store().values())
    dest = object_path(digest)
    dest.write_bytes(b"changed")
    assert inspect_store()["corrupt"] == [digest]
    dest.unlink()
    old = settings.store / "tmp" / "old.part"
    old.touch()
    past = time.time() - 7200
    os.utime(old, (past, past))
    report = inspect_store()
    assert report["stale_temps"] == ["old.part"]
    assert report["missing"] == [digest]
    assert old.exists()
    assert count(Run) == 1
