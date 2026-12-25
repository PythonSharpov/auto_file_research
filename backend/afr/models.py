from datetime import datetime
from uuid import UUID, uuid4

from sqlalchemy import BigInteger, CheckConstraint, DateTime, ForeignKey, Index, String, func, text
from sqlalchemy.dialects.postgresql import JSONB
from sqlalchemy.orm import DeclarativeBase, Mapped, mapped_column


class Base(DeclarativeBase):
    type_annotation_map = {datetime: DateTime(timezone=True), dict: JSONB, list[dict]: JSONB}


class File(Base):
    __tablename__ = "files"
    sha256: Mapped[str] = mapped_column(String(64), primary_key=True)
    sha1: Mapped[str] = mapped_column(String(40))
    md5: Mapped[str] = mapped_column(String(32))
    size: Mapped[int] = mapped_column(BigInteger)
    name: Mapped[str] = mapped_column(String(255))
    format: Mapped[str]
    mime: Mapped[str]
    header: Mapped[dict]
    parse_status: Mapped[str]
    warning: Mapped[str | None]
    created_at: Mapped[datetime] = mapped_column(server_default=func.now())
    __table_args__ = (Index("ix_files_cursor", "created_at", "sha256"),)


class Run(Base):
    __tablename__ = "runs"
    run_id: Mapped[UUID] = mapped_column(primary_key=True, default=uuid4)
    sha256: Mapped[str] = mapped_column(ForeignKey("files.sha256"))
    reason: Mapped[str]
    status: Mapped[str] = mapped_column(default="queued")
    version: Mapped[str]
    snapshot: Mapped[dict]
    created_at: Mapped[datetime] = mapped_column(server_default=func.now())
    started_at: Mapped[datetime | None]
    finished_at: Mapped[datetime | None]
    trace: Mapped[list[dict]] = mapped_column(default=list)
    error_code: Mapped[str | None]
    idempotency_key: Mapped[str | None] = mapped_column(String(128), unique=True)
    __table_args__ = (
        Index("one_auto_run", "sha256", unique=True, postgresql_where=text("reason = 'auto'")),
        Index("ix_run_history", "sha256", "created_at", "run_id"),
        CheckConstraint("reason IN ('auto','manual')"),
        CheckConstraint("status IN ('queued','running','succeeded','failed')"),
    )


class Job(Base):
    __tablename__ = "jobs"
    run_id: Mapped[UUID] = mapped_column(ForeignKey("runs.run_id"), primary_key=True)
    attempt: Mapped[int] = mapped_column(default=0)
    lease_until: Mapped[datetime] = mapped_column(server_default=func.now(), index=True)


class Batch(Base):
    __tablename__ = "batches"
    batch_id: Mapped[UUID] = mapped_column(primary_key=True, default=uuid4)
    channel: Mapped[str]
    created_at: Mapped[datetime] = mapped_column(server_default=func.now())
    idempotency_key: Mapped[str | None] = mapped_column(String(128), unique=True)
    fingerprint: Mapped[str | None] = mapped_column(String(64))


class BatchItem(Base):
    __tablename__ = "batch_items"
    batch_id: Mapped[UUID] = mapped_column(ForeignKey("batches.batch_id"), primary_key=True)
    position: Mapped[int] = mapped_column(primary_key=True)
    name: Mapped[str]
    status: Mapped[str]
    sha256: Mapped[str | None] = mapped_column(ForeignKey("files.sha256"))
    run_id: Mapped[UUID | None] = mapped_column(ForeignKey("runs.run_id"))
    error_code: Mapped[str | None]


class WatchEntry(Base):
    __tablename__ = "watch_entries"
    name: Mapped[str] = mapped_column(String(255), primary_key=True)
    fingerprint: Mapped[str] = mapped_column(String(64))
    batch_id: Mapped[UUID] = mapped_column(ForeignKey("batches.batch_id"))
    sha256: Mapped[str] = mapped_column(ForeignKey("files.sha256"))
    updated_at: Mapped[datetime] = mapped_column(server_default=func.now(), onupdate=func.now())


class Heartbeat(Base):
    __tablename__ = "heartbeats"
    service: Mapped[str] = mapped_column(primary_key=True)
    detail: Mapped[dict]
    last_seen: Mapped[datetime] = mapped_column(server_default=func.now())


class Login(Base):
    __tablename__ = "logins"
    digest: Mapped[str] = mapped_column(String(64), primary_key=True)
    expires_at: Mapped[datetime] = mapped_column(index=True)
