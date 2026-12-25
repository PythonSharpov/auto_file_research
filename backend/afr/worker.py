"""Short transactions claim and finalize jobs. No open transaction during execution."""

import logging
import time
from dataclasses import dataclass
from datetime import timedelta
from uuid import UUID

from sqlalchemy import func, select
from sqlalchemy.exc import SQLAlchemyError

from .db import Session, heartbeat
from .models import Job, Run

log = logging.getLogger(__name__)
MAX_ATTEMPTS = 3
LEASE = timedelta(seconds=30)


@dataclass(frozen=True)
class Claim:
    run_id: UUID
    attempt: int
    snapshot: dict


def claim() -> Claim | None:
    with Session.begin() as db:
        job = db.scalar(
            select(Job)
            .where(Job.lease_until <= func.now())
            .order_by(Job.lease_until, Job.run_id)
            .limit(1)
            .with_for_update(skip_locked=True)
        )
        if job is None:
            return None
        run = db.get(Run, job.run_id)
        now = db.scalar(select(func.now()))
        if job.attempt >= MAX_ATTEMPTS:
            run.status = "failed"
            run.error_code = "attempts_exhausted"
            run.finished_at = now
            db.delete(job)
            return None
        job.attempt += 1
        job.lease_until = now + LEASE
        run.status = "running"
        run.started_at = run.started_at or now
        return Claim(run.run_id, job.attempt, run.snapshot)


def _owned(db, token):
    return db.scalar(
        select(Job)
        .where(
            Job.run_id == token.run_id,
            Job.attempt == token.attempt,
            Job.lease_until > func.clock_timestamp(),
        )
        .with_for_update()
    )


def renew(token: Claim) -> bool:
    with Session.begin() as db:
        job = _owned(db, token)
        if not job:
            return False
        job.lease_until = db.scalar(select(func.clock_timestamp())) + LEASE
        return True


def finish(token: Claim, trace: list[dict], error_code: str | None = None) -> bool:
    with Session.begin() as db:
        job = _owned(db, token)
        if not job:
            return False
        run = db.get(Run, token.run_id)
        run.status = "failed" if error_code else "succeeded"
        run.error_code = error_code
        run.trace = trace
        run.finished_at = db.scalar(select(func.clock_timestamp()))
        db.delete(job)
        return True


def execute(run_id: UUID, snapshot: dict) -> list[dict]:
    # Stage 01 has exactly one supported, terminal node.
    node = snapshot["nodes"][snapshot["entry_id"]]
    if node != {"kind": "End"}:
        raise ValueError("unsupported pipeline")
    log.info("run_id=%s node=End", run_id)
    return [{"node_id": snapshot["entry_id"], "kind": node["kind"]}]


def run_one() -> bool:
    token = claim()
    if token is None:
        return False
    try:
        trace = execute(token.run_id, token.snapshot)
    except (ValueError, TypeError, KeyError):
        finish(token, [], "invalid_snapshot")
    else:
        finish(token, trace)
    return True


def main():
    logging.basicConfig(level=logging.INFO)
    pulse = 0
    while True:
        try:
            if time.monotonic() >= pulse:
                heartbeat("worker", {})
                pulse = time.monotonic() + 3
            if not run_one():
                time.sleep(0.35)
        except SQLAlchemyError:
            log.warning("worker database unavailable")
            time.sleep(2)


if __name__ == "__main__":
    main()
