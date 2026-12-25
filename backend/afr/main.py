import logging
from contextlib import asynccontextmanager
from datetime import UTC, datetime
from tempfile import TemporaryFile
from typing import Annotated
from uuid import UUID, uuid4

from fastapi import APIRouter, Depends, FastAPI, Header, Path, Query, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from sqlalchemy import select, text, tuple_
from sqlalchemy.exc import SQLAlchemyError
from starlette.concurrency import run_in_threadpool
from starlette.datastructures import UploadFile
from starlette.exceptions import HTTPException
from starlette.formparsers import MultiPartException, MultiPartParser

from . import auth, ingest, schemas
from .config import settings
from .db import Session
from .errors import Problem
from .models import File, Heartbeat, Run

log = logging.getLogger("uvicorn.error")
prefix = "/api/v1"


@asynccontextmanager
async def lifespan(app):
    settings.require_secrets()
    yield


app = FastAPI(
    title="Auto File Research",
    version="1.0.0",
    lifespan=lifespan,
    openapi_url=prefix + "/openapi.json",
    docs_url=None,
    redoc_url=None,
)
api = APIRouter(
    prefix=prefix,
    responses={
        status: {"model": schemas.APIError} for status in (401, 403, 404, 409, 413, 422, 503)
    },
)
api.include_router(auth.router)
Authorized = Annotated[str, Depends(auth.authorize)]
Hash = Annotated[str, Path(pattern=r"^[a-f0-9]{64}$")]
Limit = Annotated[int, Query(ge=1, le=100)]
Key = Annotated[str, Header(alias="Idempotency-Key", pattern=r"^[a-zA-Z0-9_.:-]{1,128}$")]


def error(request, exc):
    return JSONResponse(
        status_code=exc.status,
        content={
            "code": exc.code,
            "message": exc.message,
            "details": exc.details,
            "request_id": request.state.request_id,
        },
    )


@app.middleware("http")
async def request_context(request: Request, call_next):
    request.state.request_id = uuid4().hex
    try:
        # Keep login and non-upload bodies small, also when the proxy uses chunked transfer.
        if request.method == "POST" and request.url.path != prefix + "/files":
            payload = bytearray()
            async for chunk in request.stream():
                if len(payload) + len(chunk) > 8192:
                    raise Problem(413, "request_too_large", "Превышен размер запроса.")
                payload.extend(chunk)
            request._body = bytes(payload)
        response = await call_next(request)
    except Problem as exc:
        response = error(request, exc)
    except (OSError, SQLAlchemyError) as exc:
        log.warning("request_id=%s error=%s", request.state.request_id, type(exc).__name__)
        response = error(
            request,
            Problem(503, "service_unavailable", "Хранилище или база данных временно недоступны."),
        )
    response.headers["X-Request-ID"] = request.state.request_id
    response.headers["Cache-Control"] = "no-store"
    if request.url.path.startswith(prefix):
        log.info("request_id=%s status=%s", request.state.request_id, response.status_code)
    return response


@app.exception_handler(Problem)
async def problem(request, exc):
    return error(request, exc)


@app.exception_handler(RequestValidationError)
async def invalid(request, exc):
    return error(
        request,
        Problem(
            422,
            "validation",
            "Проверьте параметры запроса.",
            fields=[list(x["loc"]) for x in exc.errors()],
        ),
    )


@app.exception_handler(HTTPException)
async def http_error(request, exc):
    return error(
        request, Problem(exc.status_code, "http_error", "Проверьте адрес и параметры запроса.")
    )


@app.get("/health/live")
def live():
    return {"ok": True}


def service_status(db) -> schemas.Status:
    now = datetime.now(UTC)

    def service(name, seconds):
        row = db.get(Heartbeat, name)
        return {
            "alive": bool(row and (now - row.last_seen).total_seconds() < seconds),
            "last_seen": row.last_seen if row else None,
            "detail": row.detail if row else {},
        }

    return schemas.Status(
        worker=service("worker", 30),
        watcher=service("watcher", max(30, settings.watch_seconds * 3)),
    )


@app.get("/health/ready")
def ready():
    with Session() as db:
        if db.scalar(text("select version_num from alembic_version")) != "0001":
            raise Problem(503, "schema", "Ожидаются миграции.")
        state = service_status(db)
    with TemporaryFile(dir=settings.store) as probe:
        probe.write(b"ok")
        probe.flush()
    if not (state.worker.alive and state.watcher.alive):
        raise Problem(503, "background", "Ожидается сигнал фоновых процессов.")
    return {"ok": True}


@api.get("/status")
def status(channel: Authorized) -> schemas.Status:
    with Session() as db:
        return service_status(db)


UPLOAD_BODY = {
    "requestBody": {
        "required": True,
        "content": {
            "multipart/form-data": {
                "schema": {
                    "type": "object",
                    "required": ["files"],
                    "properties": {
                        "files": {"type": "array", "items": {"type": "string", "format": "binary"}}
                    },
                }
            }
        },
    }
}


@api.post("/files", openapi_extra=UPLOAD_BODY, status_code=202)
async def upload(
    request: Request,
    channel: Authorized,
    key: Annotated[
        str | None, Header(alias="Idempotency-Key", pattern=r"^[a-zA-Z0-9_.:-]{1,128}$")
    ] = None,
) -> schemas.BatchResponse:
    """One or more multipart files in input order. Reuse a key only with identical input."""
    if (
        request.headers.get("content-type", "").split(";")[0].strip().lower()
        != "multipart/form-data"
    ):
        raise Problem(422, "multipart_required", "Ожидался запрос multipart/form-data.")

    async def limited_stream():
        remaining = settings.max_batch_bytes + 1024**2
        async for chunk in request.stream():
            remaining -= len(chunk)
            if remaining < 0:
                raise Problem(413, "batch_too_large", "Превышен размер запроса.")
            yield chunk

    try:
        form = await MultiPartParser(
            request.headers, limited_stream(), max_files=settings.max_files, max_fields=0
        ).parse()
    except MultiPartException as exc:
        if "Too many files" in str(exc):
            raise Problem(413, "too_many_files", "Превышено число файлов.") from None
        raise Problem(422, "invalid_multipart", "Проверьте структуру multipart.") from None
    try:
        pairs = form.multi_items()
        if not pairs or any(k != "files" or not isinstance(v, UploadFile) for k, v in pairs):
            raise Problem(422, "missing_files", "Добавьте файлы в поле files.")
        files = [v for _, v in pairs]
        if sum(f.size or 0 for f in files) > settings.max_batch_bytes:
            raise Problem(413, "batch_too_large", "Превышен суммарный размер файлов.")
        return await run_in_threadpool(ingest.accept_uploads, files, channel, key)
    finally:
        await form.close()


@api.get("/batches/{id}")
def batch(id: UUID, channel: Authorized) -> schemas.BatchResponse:
    with Session() as db:
        return ingest.get_batch(db, id)


def find_file(db, sha):
    row = db.get(File, sha)
    if row is None:
        raise Problem(404, "not_found", "Файл не найден.")
    return row


def cards(db, rows):
    if not rows:
        return []
    # One latest run per file, including for large pages.
    runs = db.scalars(
        select(Run)
        .where(Run.sha256.in_([r.sha256 for r in rows]))
        .distinct(Run.sha256)
        .order_by(Run.sha256, Run.created_at.desc(), Run.run_id.desc())
    )
    latest = {run.sha256: schemas.RunItem.model_validate(run) for run in runs}
    return [
        schemas.FileItem.model_validate(row).model_copy(
            update={"latest_run": latest.get(row.sha256)}
        )
        for row in rows
    ]


def cursor_clause(db, stmt, model, key, cursor):
    if cursor:
        try:
            row = db.get(model, UUID(cursor) if model is Run else cursor)
        except ValueError:
            row = None
        if row is None:
            raise Problem(422, "bad_cursor", "Некорректный курсор.")
        stmt = stmt.where(
            tuple_(model.created_at, key) < tuple_(row.created_at, getattr(row, key.key))
        )
    return stmt.order_by(model.created_at.desc(), key.desc())


@api.get("/files")
def files(channel: Authorized, limit: Limit = 25, cursor: str | None = None) -> schemas.FilesPage:
    with Session() as db:
        stmt = cursor_clause(db, select(File), File, File.sha256, cursor)
        rows = db.scalars(stmt.limit(limit + 1)).all()
        return schemas.FilesPage(
            items=cards(db, rows[:limit]),
            next_cursor=rows[limit - 1].sha256 if len(rows) > limit else None,
        )


@api.get("/files/{sha256}")
def file_info(sha256: Hash, channel: Authorized) -> schemas.FileItem:
    with Session() as db:
        return cards(db, [find_file(db, sha256)])[0]


@api.get("/files/{sha256}/runs")
def history(
    sha256: Hash, channel: Authorized, limit: Limit = 25, cursor: str | None = None
) -> schemas.RunsPage:
    with Session() as db:
        find_file(db, sha256)
        stmt = cursor_clause(db, select(Run).where(Run.sha256 == sha256), Run, Run.run_id, cursor)
        rows = db.scalars(stmt.limit(limit + 1)).all()
        return schemas.RunsPage(
            items=rows[:limit],
            next_cursor=str(rows[limit - 1].run_id) if len(rows) > limit else None,
        )


@api.get("/runs/{run_id}")
def run(run_id: UUID, channel: Authorized) -> schemas.RunItem:
    with Session() as db:
        row = db.get(Run, run_id)
        if not row:
            raise Problem(404, "not_found", "Запуск не найден.")
        return schemas.RunItem.model_validate(row)


@api.post("/files/{sha256}/reanalyze", status_code=202)
def repeat(sha256: Hash, channel: Authorized, key: Key) -> schemas.RunLink:
    with Session.begin() as db:
        return schemas.RunLink(run_id=ingest.reanalyze(db, sha256, key))


app.include_router(api)
