from datetime import datetime
from typing import Any, Literal
from uuid import UUID

from pydantic import BaseModel, ConfigDict, Field


class APIError(BaseModel):
    code: str
    message: str
    details: dict
    request_id: str


class Credentials(BaseModel):
    password: str = Field(max_length=512)


class BrowserSession(BaseModel):
    csrf_token: str


class RunLink(BaseModel):
    run_id: UUID


class Step(BaseModel):
    node_id: str
    kind: str


class RunItem(RunLink):
    model_config = ConfigDict(from_attributes=True)
    sha256: str
    reason: Literal["auto", "manual"]
    status: Literal["queued", "running", "succeeded", "failed"]
    version: str
    created_at: datetime
    started_at: datetime | None
    finished_at: datetime | None
    trace: list[Step]
    error_code: str | None


class FileItem(BaseModel):
    model_config = ConfigDict(from_attributes=True)
    name: str
    sha256: str
    sha1: str
    md5: str
    format: str
    mime: str
    header: dict[str, Any]
    parse_status: str
    warning: str | None
    size: int
    created_at: datetime
    latest_run: RunItem | None = None


class FilesPage(BaseModel):
    items: list[FileItem]
    next_cursor: str | None


class RunsPage(BaseModel):
    items: list[RunItem]
    next_cursor: str | None


class Receipt(BaseModel):
    name: str
    status: Literal["new", "duplicate", "rejected"]
    sha256: str | None
    run_id: UUID | None
    error_code: str | None


class BatchResponse(BaseModel):
    batch_id: UUID
    items: list[Receipt]


class Service(BaseModel):
    alive: bool
    last_seen: datetime | None


class WatcherStatus(Service):
    detail: dict[str, Any]


class Status(BaseModel):
    worker: Service
    watcher: WatcherStatus
