import hashlib
from concurrent.futures import ThreadPoolExecutor
from threading import Barrier

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import func, select

from afr import storage, worker
from afr.config import settings
from afr.db import Session, heartbeat
from afr.main import app
from afr.models import Batch, File, Job, Run
from afr.watcher import Watcher

URL = "/api/v1"
ORIGIN = "http://testserver"


@pytest.fixture
def client():
    with TestClient(app) as c:
        yield c


@pytest.fixture
def rest(client):
    client.headers["Authorization"] = "Bearer " + settings.api_key
    return client


def upload(client, *entries, key=None, headers=None):
    data = [("files", (name, body, "application/octet-stream")) for name, body in entries]
    headers = dict(headers or {})
    if key is not None:
        headers["Idempotency-Key"] = key
    return client.post(URL + "/files", files=data, headers=headers)


def test_rest_batch_metadata_and_history(rest):
    response = upload(rest, ("document.bin", b"%PDF-1.6"), ("empty", b""), ("other", b"%PDF-1.6"))
    assert response.status_code == 202
    result = response.json()
    assert [r["status"] for r in result["items"]] == ["new", "new", "duplicate"]
    assert rest.get(URL + "/batches/" + result["batch_id"]).json() == result
    row = result["items"][0]
    sha = row["sha256"]
    assert row["run_id"] == result["items"][2]["run_id"]
    assert sha == hashlib.sha256(b"%PDF-1.6").hexdigest()
    card = rest.get(f"{URL}/files/{sha}").json()
    assert card["md5"] == hashlib.md5(b"%PDF-1.6", usedforsecurity=False).hexdigest()
    assert card["sha1"] == hashlib.sha1(b"%PDF-1.6", usedforsecurity=False).hexdigest()
    assert card["header"] == {"version": "1.6"}
    assert card["format"] == "PDF"
    assert card["latest_run"]["status"] == "queued"
    assert worker.run_one() and worker.run_one()
    runs = rest.get(f"{URL}/files/{sha}/runs").json()
    assert len(runs["items"]) == 1
    run = rest.get(f"{URL}/runs/{row['run_id']}").json()
    assert run == runs["items"][0]
    assert run["status"] == "succeeded" and run["trace"] == [{"node_id": "end", "kind": "End"}]
    a = rest.get(URL + "/files?limit=1").json()
    b = rest.get(URL + "/files", params={"cursor": a["next_cursor"], "limit": 1}).json()
    assert b["next_cursor"] is None
    assert {a["items"][0]["format"], b["items"][0]["format"]} == {"PDF", "EMPTY"}


def test_upload_replay_conflict_and_reanalysis(rest):
    first = upload(rest, ("a.txt", b"a"), key="batch-key").json()
    assert upload(rest, ("a.txt", b"a"), key="batch-key").json() == first
    assert upload(rest, ("a.txt", b"b"), key="batch-key").status_code == 409
    assert upload(rest, ("b.txt", b"a"), key="batch-key").status_code == 409
    assert upload(rest, ("b.txt", b"a")).json()["items"][0]["status"] == "duplicate"
    other = upload(rest, ("b.txt", b"b")).json()["items"][0]["sha256"]
    sha = first["items"][0]["sha256"]
    route = f"{URL}/files/{sha}"
    assert rest.post(route + "/reanalyze").status_code == 422
    headers = {"Idempotency-Key": "again1"}
    first_run = rest.post(route + "/reanalyze", headers=headers)
    assert first_run.status_code == 202
    assert first_run.json() == rest.post(route + "/reanalyze", headers=headers).json()
    assert rest.post(f"{URL}/files/{other}/reanalyze", headers=headers).status_code == 409
    assert (
        first_run.json()
        != rest.post(route + "/reanalyze", headers={"Idempotency-Key": "again2"}).json()
    )
    page = rest.get(route + "/runs?limit=2").json()
    assert [r["reason"] for r in page["items"]] == ["manual", "manual"]
    page = rest.get(route + "/runs", params={"cursor": page["next_cursor"]}).json()
    assert len(page["items"]) == 1 and page["items"][0]["reason"] == "auto"
    assert rest.get(route + "/runs?cursor=unknown").status_code == 422


def test_errors_and_limits_are_scoped(rest, monkeypatch):
    monkeypatch.setattr(settings, "max_file_bytes", 3)
    response = upload(rest, ("../escape", b"ab"), ("large", b"abcd"), ("ok", b"ab"))
    assert response.status_code == 202
    items = response.json()["items"]
    assert [r["error_code"] for r in items] == ["invalid_name", "file_too_large", None]
    assert "../" not in response.text
    assert not list((settings.store / "tmp").iterdir())
    monkeypatch.setattr(settings, "max_batch_bytes", 4)
    assert upload(rest, ("a", b"aaa"), ("b", b"bb")).status_code == 413
    monkeypatch.setattr(settings, "max_files", 1)
    assert upload(rest, ("a", b"a"), ("b", b"b")).status_code == 413
    assert rest.post(URL + "/files", data={"foo": "bar"}).status_code == 422
    assert rest.post(URL + "/files", files={"wrong": ("x", b"abc")}).status_code == 422
    assert rest.get(URL + "/files/" + "0" * 64).status_code == 404
    assert rest.get(URL + "/files/invalid").status_code == 422
    assert rest.get(URL + "/files?limit=101").status_code == 422
    assert len(rest.get(URL + "/files").json()["items"]) == 1


def test_storage_error_never_marks_new_file_ready(rest, monkeypatch):
    def no_space(staged):
        raise OSError("private server path")

    monkeypatch.setattr(storage, "publish", no_space)
    r = upload(rest, ("valid", b"abc"))
    assert r.json()["items"][0]["error_code"] == "storage_error"
    assert "private" not in r.text
    assert not list((settings.store / "tmp").iterdir())
    assert rest.get(URL + "/files").json()["items"] == []


def test_auth_origin_csrf_logout(client):
    assert client.get(URL + "/files").status_code == 401
    api_key = {"Authorization": "Bearer wrong"}
    assert client.get(URL + "/files", headers=api_key).status_code == 401
    secret = {"password": settings.password}
    origin = {"Origin": ORIGIN}
    denied = client.post(URL + "/auth/login", json=secret, headers={"Origin": "http://other"})
    assert denied.status_code == 403
    assert denied.headers["x-request-id"] == denied.json()["request_id"]
    assert settings.password not in denied.text
    assert (
        client.post(URL + "/auth/login", json={"password": "wrong"}, headers=origin).status_code
        == 401
    )
    result = client.post(URL + "/auth/login", json=secret, headers=origin)
    assert "httponly" in result.headers["set-cookie"].lower()
    assert "samesite=strict" in result.headers["set-cookie"].lower()
    assert client.get(URL + "/auth/session").json() == result.json()
    token = result.json()["csrf_token"]
    headers = {**origin, "X-CSRF-Token": token}
    assert upload(client, ("a", b"a"), headers=origin).status_code == 403
    assert (
        upload(client, ("a", b"a"), headers={**headers, "Origin": "http://other"}).status_code
        == 403
    )
    assert upload(client, ("a", b"a"), headers=headers).status_code == 202
    assert client.post(URL + "/auth/logout", headers=headers).status_code == 204
    assert client.get(URL + "/files").status_code == 401


def test_web_api_watcher_same_content(client):
    login = client.post(
        URL + "/auth/login", headers={"Origin": ORIGIN}, json={"password": settings.password}
    ).json()
    browser_headers = {"Origin": ORIGIN, "X-CSRF-Token": login["csrf_token"]}
    api_headers = {"Authorization": "Bearer " + settings.api_key}
    (settings.inbox / "folder").write_bytes(b"identical")
    watcher = Watcher()
    watcher.scan()
    barrier = Barrier(3)

    def submit(channel):
        barrier.wait(timeout=10)
        if channel == "watcher":
            assert watcher.scan()["accepted"] == 1
            return
        response = upload(
            client,
            (channel, b"identical"),
            headers=api_headers if channel == "rest" else browser_headers,
        )
        assert response.status_code == 202

    with ThreadPoolExecutor(max_workers=3) as pool:
        list(pool.map(submit, ("web", "rest", "watcher")))
    with Session() as db:
        assert set(db.scalars(select(Batch.channel))) == {"web", "rest", "watcher"}
        for model in File, Job, Run:
            assert db.scalar(select(func.count()).select_from(model)) == 1
    assert len(list((settings.store / "objects").glob("*/*/*"))) == 1


def test_concurrent_replays(rest):
    def send(_):
        return upload(rest, ("first", b"abc"), key="shared").json()

    with ThreadPoolExecutor(max_workers=4) as pool:
        batches = list(pool.map(send, range(4)))
        assert all(result == batches[0] for result in batches)
        sha = batches[0]["items"][0]["sha256"]

        def repeat(_):
            return rest.post(
                URL + f"/files/{sha}/reanalyze", headers={"Idempotency-Key": "same"}
            ).json()

        runs = list(pool.map(repeat, range(4)))
    assert all(r["run_id"] == runs[0]["run_id"] for r in runs)
    assert len(rest.get(URL + f"/files/{sha}/runs").json()["items"]) == 2


def test_readiness_and_status(rest):
    assert rest.get("/health/live").status_code == 200
    assert rest.get("/health/ready").status_code == 503
    heartbeat("worker", {})
    heartbeat("watcher", {"pending": 1})
    assert rest.get("/health/ready").status_code == 200
    assert rest.get(URL + "/status").json()["watcher"]["detail"]["pending"] == 1
