import hashlib
import hmac
import secrets
from datetime import UTC, datetime, timedelta

from fastapi import APIRouter, Depends, Request, Response
from fastapi.security import APIKeyCookie, HTTPBearer
from sqlalchemy import delete, func, select

from .config import settings
from .db import Session
from .errors import Problem
from .models import Login
from .schemas import BrowserSession, Credentials

router = APIRouter(prefix="/auth", tags=["auth"])
COOKIE = "afr_session"
LIFETIME = 8 * 3600
session_auth = APIKeyCookie(
    name=COOKIE,
    auto_error=False,
    description="Browser session. Include Origin and X-CSRF-Token on writes.",
)
api_auth = HTTPBearer(auto_error=False, description="Local AFR_API_KEY")


def _secret(value: str) -> str:
    return hmac.new(settings.session_secret.encode(), value.encode(), hashlib.sha256).hexdigest()


def _same(provided: str, expected: str) -> bool:
    return bool(expected) and secrets.compare_digest(provided.encode(), expected.encode())


def _check_origin(request: Request):
    if request.headers.get("origin") not in settings.origins:
        raise Problem(403, "origin", "Недопустимый источник запроса.")


def browser(request: Request, _cookie=Depends(session_auth)) -> str:
    token = request.cookies.get(COOKIE, "")
    if token:
        with Session() as db:
            if db.scalar(
                select(Login.digest).where(
                    Login.digest == _secret(token), Login.expires_at > func.now()
                )
            ):
                if request.method != "GET":
                    _check_origin(request)
                    if not _same(request.headers.get("x-csrf-token", ""), _secret("csrf:" + token)):
                        raise Problem(403, "csrf", "Обновите страницу для подтверждения запроса.")
                return token
    raise Problem(401, "unauthorized", "Войдите в систему.")


def authorize(request: Request, _token=Depends(api_auth), _cookie=Depends(session_auth)) -> str:
    if "origin" in request.headers and request.method != "GET":
        _check_origin(request)
    if "authorization" in request.headers:
        if (
            _same(request.headers["authorization"], "Bearer " + settings.api_key)
            and settings.api_key
        ):
            return "rest"
        raise Problem(401, "invalid_key", "Неверный ключ API.")
    browser(request)
    return "web"


@router.post("/login")
def login(request: Request, response: Response, credentials: Credentials) -> BrowserSession:
    _check_origin(request)
    if not _same(credentials.password, settings.password):
        raise Problem(401, "bad_password", "Неверный пароль.")
    token = secrets.token_urlsafe(32)
    previous = _secret(request.cookies.get(COOKIE, ""))
    with Session.begin() as db:
        db.execute(
            delete(Login).where((Login.expires_at <= func.now()) | (Login.digest == previous))
        )
        db.add(
            Login(digest=_secret(token), expires_at=datetime.now(UTC) + timedelta(seconds=LIFETIME))
        )
    response.set_cookie(
        COOKIE, token, max_age=LIFETIME, httponly=True, samesite="strict", path="/api/v1"
    )
    return BrowserSession(csrf_token=_secret("csrf:" + token))


@router.get("/session")
def current(token: str = Depends(browser)) -> BrowserSession:
    return BrowserSession(csrf_token=_secret("csrf:" + token))


@router.post("/logout", status_code=204)
def logout(response: Response, token: str = Depends(browser)):
    with Session.begin() as db:
        db.execute(delete(Login).where(Login.digest == _secret(token)))
    response.delete_cookie(COOKIE, path="/api/v1")
