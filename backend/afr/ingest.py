"""One registration path for HTTP and inbox. No filesystem compensation on rollback."""

import hashlib
import json
from dataclasses import dataclass
from uuid import UUID

from sqlalchemy import select, text
from sqlalchemy.dialects.postgresql import insert

from . import storage
from .db import Session
from .errors import Problem
from .models import Batch, BatchItem, File, Job, Run
from .storage import Rejected, Staged


@dataclass
class Entry:
    name: str
    staged: Staged | None
    error_code: str | None = None


def enqueue(db, sha256: str, key: str | None = None) -> Run:
    run = Run(
        sha256=sha256,
        reason="manual" if key else "auto",
        version="initial-v1",
        snapshot={"entry_id": "end", "nodes": {"end": {"kind": "End"}}},
        idempotency_key=key,
    )
    db.add(run)
    db.flush()
    db.add(Job(run_id=run.run_id))
    return run


def _lock_key(db, namespace: int, key: str):
    # Separate two-int namespaces from watcher filename locks.
    db.execute(
        text("SELECT pg_advisory_xact_lock(:namespace,hashtext(:key))"),
        {"namespace": namespace, "key": key},
    )


def conflict():
    return Problem(409, "idempotency_conflict", "Этот ключ уже использован для другого запроса.")


def reanalyze(db, sha256: str, key: str) -> UUID:
    _lock_key(db, 1, key)
    previous = db.scalar(select(Run).where(Run.idempotency_key == key))
    if previous:
        if previous.sha256 != sha256:
            raise conflict()
        return previous.run_id
    file = db.get(File, sha256)
    if not file:
        raise Problem(404, "not_found", "Файл не найден.")
    path = storage.object_path(sha256)
    if not path.is_file() or path.is_symlink() or path.stat().st_size != file.size:
        raise Problem(409, "missing_original", "Ошибка целостности оригинала. Запустите сверку.")
    with path.open("rb") as original:
        if hashlib.file_digest(original, "sha256").hexdigest() != sha256:
            raise Problem(409, "corrupt_original", "Хеш оригинала изменился. Запустите сверку.")
    return enqueue(db, sha256, key).run_id


def _register_file(db, staged: Staged, name: str):
    storage.publish(staged)
    data = {
        field: getattr(staged, field)
        for field in (
            "sha256",
            "sha1",
            "md5",
            "size",
            "format",
            "mime",
            "header",
            "parse_status",
            "warning",
        )
    }
    stmt = (
        insert(File)
        .values(name=name, **data)
        .on_conflict_do_nothing(index_elements=["sha256"])
        .returning(File.sha256)
    )
    if db.scalar(stmt):
        return "new", enqueue(db, staged.sha256).run_id
    latest = db.scalars(
        select(Run.run_id)
        .where(Run.sha256 == staged.sha256)
        .order_by(Run.created_at.desc(), Run.run_id.desc())
        .limit(1)
    ).one()
    return "duplicate", latest


def get_batch(db, batch_id: UUID) -> dict:
    if db.get(Batch, batch_id) is None:
        raise Problem(404, "not_found", "Партия не найдена.")
    rows = db.scalars(
        select(BatchItem).where(BatchItem.batch_id == batch_id).order_by(BatchItem.position)
    )
    return {
        "batch_id": batch_id,
        "items": [
            {k: getattr(row, k) for k in ("name", "status", "sha256", "run_id", "error_code")}
            for row in rows
        ],
    }


def _batch(db, entries: list[Entry], channel: str, key=None, fingerprint=None) -> dict:
    if key:
        _lock_key(db, 2, key)
        existing = db.scalar(select(Batch).where(Batch.idempotency_key == key))
        if existing:
            if existing.fingerprint != fingerprint:
                raise conflict()
            return get_batch(db, existing.batch_id)
    batch = Batch(channel=channel, idempotency_key=key, fingerprint=fingerprint)
    db.add(batch)
    db.flush()
    # Lock insertions in digest order. Opposite multipart orders cannot deadlock.
    rows = []
    for position, entry in sorted(
        enumerate(entries), key=lambda p: p[1].staged.sha256 if p[1].staged else ""
    ):
        row = BatchItem(
            batch_id=batch.batch_id,
            position=position,
            name=entry.name,
            status="rejected",
            error_code=entry.error_code,
        )
        if entry.staged:
            try:
                status, run_id = _register_file(db, entry.staged, entry.name)
            except Rejected as exc:
                row.error_code = exc.code
            except OSError:
                row.error_code = "storage_error"
            else:
                row.sha256 = entry.staged.sha256
                row.status = status
                row.run_id = run_id
        rows.append(row)
    db.add_all(rows)
    db.flush()
    return get_batch(db, batch.batch_id)


def register(session, staged: Staged, name: str, channel: str = "watcher") -> dict:
    return _batch(session, [Entry(name, staged)], channel)


def accept_uploads(files, channel: str, key: str | None) -> dict:
    entries = []
    signature = []
    try:
        for upload in files:
            name = upload.filename or ""
            try:
                staged = storage.stage(upload.file, name)
            except (Rejected, OSError) as exc:
                reason = exc.code if isinstance(exc, Rejected) else "storage_error"
                # Never store rejected paths or control characters in PostgreSQL.
                entries.append(
                    Entry("Без имени" if reason == "invalid_name" else name, None, reason)
                )
                if key:
                    upload.file.seek(0)
                    digest = hashlib.file_digest(upload.file, "sha256").hexdigest()
            else:
                entries.append(Entry(name, staged))
                digest = staged.sha256
            if key:
                signature.append((name, digest))
        fingerprint = hashlib.sha256(json.dumps(signature).encode()).hexdigest() if key else None
        with Session.begin() as db:
            return _batch(db, entries, channel, key, fingerprint)
    finally:
        for entry in entries:
            if entry.staged:
                storage.discard(entry.staged)
