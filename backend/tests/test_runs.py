"""Job lifecycle tests against PostgreSQL. Advance leases in SQL instead of sleeping."""

import io
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from threading import Barrier

import pytest
from sqlalchemy import func, select

from afr import worker
from afr.db import Session
from afr.errors import Problem
from afr.ingest import reanalyze, register
from afr.models import Batch, File, Job, Run
from afr.reconcile import inspect_store
from afr.storage import object_path, stage

END = [{"node_id": "end", "kind": "End"}]


def _upload(data=b"sample", channel="api"):
    name = f"{channel}.txt"
    staged = stage(io.BytesIO(data), name)
    with Session.begin() as db:
        return register(db, staged, name, channel=channel)["items"][0]


def _set_lease(run_id, seconds=-1):
    with Session.begin() as db:
        deadline = db.scalar(select(func.clock_timestamp())) + timedelta(seconds=seconds)
        db.get(Job, run_id).lease_until = deadline
        return deadline


def _assert_counts(files, runs, jobs):
    with Session() as db:
        for model, expected in ((File, files), (Run, runs), (Job, jobs)):
            assert db.scalar(select(func.count()).select_from(model)) == expected


def test_three_concurrent_channels_one_auto_run():
    barrier = Barrier(3)

    def submit(channel):
        barrier.wait(timeout=10)
        return _upload(channel=channel)

    with ThreadPoolExecutor(max_workers=3) as executor:
        results = list(executor.map(submit, ("web", "api", "watcher")))
    assert sorted(item["status"] for item in results) == ["duplicate", "duplicate", "new"]
    assert len({item["sha256"] for item in results}) == 1
    assert len({item["run_id"] for item in results}) == 1
    _assert_counts(1, 1, 1)
    assert not any(inspect_store().values())


def test_initial_end_and_duplicate_after_success():
    item = _upload()
    run_id = item["run_id"]
    with Session() as db:
        run = db.get(Run, run_id)
        assert run.status == "queued" and run.reason == "auto"
        assert run.version == "initial-v1"
        assert run.trace == [] and run.started_at is None and run.finished_at is None
        assert db.get(Job, run_id).attempt == 0
    assert worker.run_one()
    assert not worker.run_one()
    with Session() as db:
        run = db.get(Run, run_id)
        assert run.status == "succeeded" and run.error_code is None
        assert run.trace == END
        assert run.created_at <= run.started_at <= run.finished_at
    duplicate = _upload(channel="watcher")
    assert duplicate["status"] == "duplicate"
    assert duplicate["run_id"] == run_id
    _assert_counts(1, 1, 0)


def test_claim_skips_locked_job():
    first = _upload(b"first")["run_id"]
    second = _upload(b"second")["run_id"]
    with ThreadPoolExecutor(max_workers=1) as pool, Session.begin() as db:
        db.scalar(select(Job).where(Job.run_id == first).with_for_update())
        claim = pool.submit(worker.claim).result(timeout=5)
        assert claim.run_id == second
    assert worker.claim().run_id == first


def test_lease_renewal_expiry_reclaim_and_late_completion():
    run_id = _upload()["run_id"]
    first = worker.claim()
    assert first.run_id == run_id and first.attempt == 1
    assert worker.claim() is None
    deadline = _set_lease(run_id, seconds=5)
    assert worker.renew(first)
    with Session() as db:
        assert db.get(Job, run_id).lease_until > deadline
        run = db.get(Run, run_id)
        assert run.status == "running"
        started = run.started_at

    _set_lease(run_id)
    assert not worker.renew(first)
    assert not worker.finish(first, END)
    second = worker.claim()
    assert second.run_id == run_id and second.attempt == 2
    assert not worker.renew(first)
    assert not worker.finish(first, [], "late_failure")
    assert worker.finish(second, worker.execute(run_id, second.snapshot))
    assert not worker.finish(first, [], "late_failure")
    assert not worker.finish(second, [], "double_finish")
    with Session() as db:
        run = db.get(Run, run_id)
        assert run.status == "succeeded" and run.trace == END
        assert run.error_code is None and run.started_at == started
    _assert_counts(1, 1, 0)


def test_repeated_worker_crashes_exhaust_attempts():
    run_id = _upload()["run_id"]
    for attempt in range(1, worker.MAX_ATTEMPTS + 1):
        token = worker.claim()
        assert token.attempt == attempt and token.run_id == run_id
        _set_lease(run_id)
    assert worker.claim() is None
    assert not worker.finish(token, END)
    with Session() as db:
        run = db.get(Run, run_id)
        assert run.status == "failed" and run.error_code == "attempts_exhausted"
        assert run.trace == [] and run.finished_at is not None
    _assert_counts(1, 1, 0)


@pytest.mark.parametrize(
    "bad_snapshot",
    [{}, {"entry_id": "unsupported", "nodes": {"unsupported": {"kind": "Action"}}}],
)
def test_invalid_snapshot_is_terminal(bad_snapshot):
    run_id = _upload()["run_id"]
    with Session.begin() as db:
        db.get(Run, run_id).snapshot = bad_snapshot
    assert worker.run_one()
    with Session() as db:
        run = db.get(Run, run_id)
        assert run.status == "failed" and run.error_code == "invalid_snapshot"
        assert run.finished_at is not None and run.trace == []
    _assert_counts(1, 1, 0)


def test_rollback_between_publish_and_commit_then_retry():
    staged = stage(io.BytesIO(b"sample"), "original")
    with pytest.raises(RuntimeError, match="rollback"):
        with Session.begin() as db:
            register(db, staged, "original", channel="api")
            assert object_path(staged.sha256).read_bytes() == b"sample"
            raise RuntimeError("forced rollback")
    _assert_counts(0, 0, 0)
    with Session() as db:
        assert db.scalar(select(func.count()).select_from(Batch)) == 0
    assert inspect_store()["orphans"] == [staged.sha256]
    assert _upload()["status"] == "new"
    assert _upload()["status"] == "duplicate"
    assert not any(inspect_store().values())
    _assert_counts(1, 1, 1)


def test_corrupt_and_missing_original_restore_without_extra_run():
    item = _upload()
    sha256 = item["sha256"]
    assert worker.run_one()
    path = object_path(sha256)
    path.write_bytes(b"broken")  # Same length as "sample".
    assert inspect_store()["corrupt"] == [sha256]
    with pytest.raises(Problem) as exc, Session.begin() as db:
        reanalyze(db, sha256, "manual-key-corrupt")
    assert exc.value.status == 409
    rejected = _upload()
    assert rejected["status"] == "rejected" and rejected["error_code"] == "object_conflict"
    assert path.read_bytes() == b"broken"
    path.unlink()
    assert inspect_store()["missing"] == [sha256]
    with pytest.raises(Problem) as exc, Session.begin() as db:
        reanalyze(db, sha256, "manual-key-missing")
    assert exc.value.status == 409 and exc.value.code == "missing_original"
    recovered = _upload()
    assert recovered["status"] == "duplicate" and recovered["run_id"] == item["run_id"]
    assert path.read_bytes() == b"sample"
    assert not any(inspect_store().values())
    _assert_counts(1, 1, 0)
