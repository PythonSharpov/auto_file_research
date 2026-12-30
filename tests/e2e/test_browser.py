"""Run against the isolated stack. All fixtures contain inert, synthetic bytes."""

import hashlib
import json
import os
import struct
import threading
import time
import urllib.request
import zlib
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from uuid import uuid4

import pytest
from playwright.sync_api import Page, Route, expect, sync_playwright


@pytest.fixture(scope="module")
def browser():
    assert os.environ.get("AFR_TESTING") == "1", "Use the temporary test stack."
    with sync_playwright() as engine:
        app = engine.chromium.launch(executable_path=os.getenv("CHROME_PATH") or None)
        yield app
        app.close()


@pytest.fixture
def page(browser):
    context = browser.new_context(base_url=os.environ["AFR_URL"], locale="ru-RU")
    errors = []
    tab = context.new_page()
    tab.on("pageerror", lambda exc: errors.append(str(exc)))
    tab.goto("/")
    login(tab, "admin", os.environ["AFR_TEST_PASSWORD"])
    yield tab
    context.close()
    assert not errors


def login(page: Page, username: str, password: str):
    page.get_by_label("Логин", exact=True).fill(username)
    page.get_by_label("Пароль", exact=True).fill(password)
    page.get_by_role("button", name="Войти").click()
    page.get_by_role("link", name="Архив", exact=True).click()
    expect(page.get_by_role("heading", name="Архив файлов")).to_be_visible(
        timeout=15000
    )


def headers(page: Page):
    csrf = page.request.get("/api/v1/auth/session").json()["csrf_token"]
    return {"Origin": os.environ["AFR_URL"].rstrip("/"), "X-CSRF-Token": csrf}


def issue_key(page: Page):
    response = page.request.post(
        "/api/v1/keys", data={"label": uuid4().hex, "days": 1}, headers=headers(page)
    )
    assert response.status == 201
    return response.json()["token"]


def sample(name: str, data: bytes):
    return {"name": name, "mimeType": "application/octet-stream", "buffer": data}


def png():
    def chunk(tag, data):
        return (
            struct.pack(">I", len(data))
            + tag
            + data
            + struct.pack(">I", zlib.crc32(tag + data))
        )

    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 3, 8, 2, 0, 0, 0))
        + chunk(b"tEXt", b"AFR\x00" + uuid4().hex.encode())
        + chunk(b"IDAT", zlib.compress(b"\x00" * 21))
        + chunk(b"IEND", b"")
    )


def responsive(page: Page):
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")


def test_i02_i03_i10_single_upload_history_and_logout(page: Page):
    data = png()
    name = f"рисунок-{uuid4().hex}.txt"
    with page.expect_file_chooser() as picker:
        page.get_by_role("button", name="Выбрать файлы").click()
    picker.value.set_files(sample(name, data))
    expect(page.get_by_text("Новый", exact=True)).to_be_visible()
    page.get_by_role("link", name="Открыть").click()
    expect(page.get_by_role("heading", name=name)).to_be_visible()
    expect(page.get_by_text("PNG", exact=True)).to_be_visible()
    expect(page.get_by_text("Ширина", exact=True).locator("+ dd")).to_have_text("2")
    expect(page.get_by_text("Высота", exact=True).locator("+ dd")).to_have_text("3")
    for title, digest in [
        ("SHA-256", hashlib.sha256(data)),
        ("SHA-1", hashlib.sha1(data, usedforsecurity=False)),
        ("MD5", hashlib.md5(data, usedforsecurity=False)),
    ]:
        expect(page.get_by_text(digest.hexdigest(), exact=True)).to_be_visible()
        expect(page.get_by_role("button", name="Копировать " + title)).to_be_enabled()
    expect(page.get_by_text("Начальный конвейер без действий")).to_be_visible()
    expect(page.get_by_text("Инициатор · admin")).to_be_visible()
    history = page.get_by_role("region", name="История поступлений")
    expect(history.get_by_text("admin · Браузер")).to_be_visible()
    expect(page.get_by_text("End", exact=True)).to_be_visible(timeout=20000)
    expect(page.get_by_text("Завершён", exact=True)).to_be_visible()
    page.get_by_text("Подробности запуска").click()
    expect(page.get_by_text("Окончание", exact=True)).to_be_visible()
    page.reload()
    expect(page.get_by_text("End", exact=True)).to_have_count(1)
    page.set_viewport_size({"width": 360, "height": 780})
    responsive(page)
    page.get_by_role("link", name="К архиву").click()
    expect(page.get_by_role("link", name=name)).to_be_visible()
    responsive(page)
    page.get_by_role("button", name="Статус сервисов").click()
    expect(page.get_by_role("heading", name="Отслеживаемая папка")).to_be_visible()
    expect(page.get_by_role("heading", name="Очередь обработки")).to_be_visible()
    expect(
        page.get_by_text("Обработчики", exact=True).locator("+ dd")
    ).not_to_have_text("0")
    page.keyboard.press("Escape")
    page.get_by_role("button", name="Выйти").click()
    expect(page.get_by_label("Логин", exact=True)).to_be_visible()
    expect(page.get_by_text(name)).to_have_count(0)
    assert page.request.get("/api/v1/files").status == 401


def test_i02_i07_drop_batch_and_retry_one_rejection(page: Page):
    page.set_viewport_size({"width": 390, "height": 844})
    dropped = page.evaluate_handle(
        """mark => {
            const dt = new DataTransfer();
            dt.items.add(new File([mark], 'первая запись.txt'));
            dt.items.add(new File([mark], 'вторая запись.txt'));
            dt.items.add(new File([mark], 'x'.repeat(260)));
            dt.items.add(new File(['%PDF'], 'часть.bin'));
            return dt;
        }""",
        uuid4().hex,
    )
    page.get_by_text("Перетащите файлы сюда").dispatch_event(
        "drop", {"dataTransfer": dropped}
    )
    expect(page.get_by_text("Дубликат", exact=True).first).to_be_visible()
    expect(page.get_by_text("Недопустимое имя файла", exact=False)).to_be_visible()
    expect(page.get_by_role("link", name="Открыть")).to_have_count(3)
    responsive(page)
    with page.expect_response("**/api/v1/files") as result:
        page.get_by_role("button", name="Повторить отправку").click()
    assert [row["status"] for row in result.value.json()["items"]] == ["rejected"]
    page.get_by_role("link", name="Открыть").last.click()
    expect(page.get_by_text("Заголовок обрезан.", exact=False)).to_be_visible()
    responsive(page)


def test_i05_repeat_after_lost_response(page: Page):
    page.locator("input[type=file]").set_input_files(sample("сеанс.txt", uuid4().bytes))
    page.get_by_role("link", name="Открыть").click()
    expect(page.get_by_text("End", exact=True)).to_be_visible(timeout=20000)
    keys = []

    def interrupted(route: Route):
        keys.append(route.request.headers["idempotency-key"])
        if len(keys) == 1:
            # Commit the operation on the real server, then lose the response.
            assert route.fetch().status == 202
            route.abort()
        else:
            route.continue_()

    page.route("**/reanalyze", interrupted)
    repeat = page.get_by_role("button", name="Повторить анализ", exact=True)
    repeat.click()
    page.get_by_role("button", name="Отмена").click()
    assert not keys
    repeat.click()
    page.get_by_role("button", name="Запустить анализ").click()
    page.get_by_role("button", name="Повторить запрос").click()
    expect(page.get_by_text("End", exact=True)).to_have_count(2, timeout=20000)
    assert len(keys) == 2 and keys[0] == keys[1]
    repeat.click()
    page.get_by_role("button", name="Запустить анализ").click()
    expect(page.get_by_text("End", exact=True)).to_have_count(3, timeout=20000)
    assert len(keys) == 3 and keys[2] != keys[1]


def test_i04_same_bytes_over_all_channels(page: Page):
    name = f"parallel-{uuid4().hex}.txt"
    data = uuid4().hex.encode()
    digest = hashlib.sha256(data).hexdigest()
    inbox = Path(os.environ["AFR_INBOX"])
    path = inbox / name
    staged = path.with_suffix(".part")
    staged.write_bytes(data)
    start = threading.Event()
    token = issue_key(page)
    uploads = f"/api/v1/files/{digest}/uploads"

    def rest_and_watcher():
        boundary = uuid4().hex
        body = (
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="files"; filename="{name}"'
                "\r\nContent-Type: application/octet-stream\r\n\r\n"
            ).encode()
            + data
            + f"\r\n--{boundary}--\r\n".encode()
        )
        request = urllib.request.Request(
            os.environ["AFR_URL"].rstrip("/") + "/api/v1/files",
            data=body,
            headers={
                "Content-Type": "multipart/form-data; boundary=" + boundary,
                "Authorization": "Bearer " + token,
            },
        )
        assert start.wait(15)
        staged.rename(path)
        path.with_name(name + ".ready").touch()
        with urllib.request.urlopen(request, timeout=20) as response:
            assert response.status == 202
            return json.load(response)["items"][0]

    def release(route: Route):
        start.set()
        route.continue_()

    page.route("**/api/v1/files", release, times=1)
    with ThreadPoolExecutor(max_workers=1) as pool:
        future = pool.submit(rest_and_watcher)
        with page.expect_response("**/api/v1/files") as receipt:
            page.locator("input[type=file]").set_input_files(sample(name, data))
        web = receipt.value.json()["items"][0]
        rest = future.result(timeout=30)
    assert web["sha256"] == rest["sha256"] == digest
    assert web["run_id"] == rest["run_id"]
    assert sum(row["status"] == "new" for row in (web, rest)) <= 1
    deadline = time.monotonic() + 25
    while time.monotonic() < deadline:
        rows = page.request.get(uploads).json()["items"]
        if len(rows) == 3:
            break
        time.sleep(0.15)
    else:
        pytest.fail("The watcher did not acknowledge the staged file")
    assert {(item["actor_login"], item["channel"]) for item in rows} == {
        ("admin", "rest"),
        ("admin", "web"),
        ("watcher", "watcher"),
    }
    assert all(item["created_at"] for item in rows)
    assert sum(item["status"] == "new" for item in rows) == 1
    runs = page.request.get(f"/api/v1/files/{digest}/runs").json()
    assert [(r["run_id"], r["reason"]) for r in runs["items"]] == [
        (web["run_id"], "auto")
    ]
    page.get_by_role("button", name="Обновить").click()
    expect(page.get_by_role("link", name=name)).to_have_count(1)


def test_g06_g11_g16_access_roles_and_upload_attribution(page: Page, browser):
    data = uuid4().bytes
    digest = hashlib.sha256(data).hexdigest()
    page.locator("input[type=file]").set_input_files(sample("первый.bin", data))
    expect(page.get_by_role("link", name="Открыть")).to_be_visible()
    page.get_by_role("link", name="Пользователи").click()
    page.set_viewport_size({"width": 375, "height": 800})
    page.get_by_role("button", name="Добавить пользователя").click()
    dialog = page.get_by_role("dialog")
    username, password = "viewer-" + uuid4().hex, uuid4().hex
    dialog.get_by_label("Логин").fill(username)
    dialog.get_by_label("Новый пароль").fill(password)
    dialog.get_by_role("combobox").select_option("viewer")
    dialog.get_by_role("button", name="Создать пользователя").click()
    row = page.get_by_role("listitem").filter(has_text=username)
    expect(row.get_by_text("Наблюдатель")).to_be_visible()
    responsive(page)
    other = browser.new_context(base_url=os.environ["AFR_URL"], locale="ru-RU")
    try:
        viewer = other.new_page()
        viewer.goto("/")
        login(viewer, username, password)
        expect(
            viewer.get_by_text("У вас доступ только для чтения", exact=False)
        ).to_be_visible()
        expect(viewer.get_by_role("link", name="Пользователи")).to_have_count(0)
        expect(viewer.locator("input[type=file]")).to_have_count(0)
        assert viewer.request.get("/api/v1/users").status == 403
        viewer.locator(f'a[href="#/files/{digest}"]').click()
        expect(viewer.get_by_text("End", exact=True)).to_be_visible(timeout=20000)
        expect(viewer.get_by_role("button", name="Повторить анализ")).to_have_count(0)
        auth = {**headers(viewer), "Idempotency-Key": uuid4().hex}
        assert (
            viewer.request.post(
                f"/api/v1/files/{digest}/reanalyze", headers=auth
            ).status
            == 403
        )

        for role, expected in (("editor", "Редактор"), ("analyst", "Аналитик")):
            row.get_by_role("button").click()
            dialog.get_by_role("combobox").select_option(role)
            dialog.get_by_role("button", name="Сохранить").click()
            expect(row.get_by_text(expected)).to_be_visible()
            assert (
                viewer.request.get("/api/v1/auth/session").json()["user"]["role"]
                == role
            )

        viewer.goto("/#/archive")
        viewer.locator("input[type=file]").set_input_files(sample("второй.bin", data))
        expect(viewer.get_by_text("Дубликат", exact=True)).to_be_visible()
        viewer.get_by_role("link", name="Открыть").click()
        uploads = viewer.get_by_role("region", name="История поступлений")
        expect(uploads.get_by_role("listitem")).to_have_count(2)
        expect(uploads.get_by_text(username + " · Браузер")).to_be_visible()
        expect(uploads.get_by_text("admin · Браузер")).to_be_visible()
        expect(viewer.get_by_text("End", exact=True)).to_have_count(1)
        viewer.get_by_role("button", name="Повторить анализ").click()
        viewer.get_by_role("button", name="Запустить анализ").click()
        expect(viewer.get_by_text("End", exact=True)).to_have_count(2, timeout=20000)
        expect(viewer.get_by_text("Инициатор · " + username)).to_be_visible()
        key = issue_key(viewer)

        row.get_by_role("button").click()
        dialog.get_by_label("Разрешить вход").uncheck()
        dialog.get_by_role("button", name="Сохранить").click()
        expect(row.get_by_text("Заблокирована")).to_be_visible()
        assert viewer.request.get("/api/v1/auth/session").status == 401
        assert (
            viewer.request.get(
                "/api/v1/files", headers={"Authorization": "Bearer " + key}
            ).status
            == 401
        )
        viewer.reload()
        expect(viewer.get_by_label("Логин", exact=True)).to_be_visible()
    finally:
        other.close()


def test_q13_upload_actor_comes_from_authenticated_account(page: Page):
    admin = page.request.get("/api/v1/auth/session").json()["user"]
    username, password = "sender-" + uuid4().hex, uuid4().hex
    created = page.request.post(
        "/api/v1/users",
        headers=headers(page),
        data={"login": username, "password": password, "role": "analyst"},
    )
    assert created.status == 201
    sender_id = created.json()["id"]
    page.get_by_role("button", name="Выйти").click()
    login(page, username, password)
    auth = {"Authorization": "Bearer " + issue_key(page)}
    data = uuid4().bytes
    ref = "/api/v1/files/" + hashlib.sha256(data).hexdigest()
    file = sample("identity.bin", data)
    # A multipart author field must reject the entire batch, including the valid file.
    refused = page.request.post(
        "/api/v1/files", headers=auth, multipart={"files": file, "actor_id": admin["id"]}
    )
    assert refused.status == 422 and refused.json()["code"] == "missing_files"
    assert page.request.get(ref).status == 404

    receipt = page.request.post(
        "/api/v1/files",
        headers={**auth, "X-Actor-ID": admin["id"], "X-Actor-Login": admin["login"]},
        params={"actor_id": admin["id"], "actor_login": admin["login"], "channel": "watcher"},
        multipart={"files": file},
    )
    assert receipt.status == 202
    upload, = page.request.get(ref + "/uploads").json()["items"]
    assert (upload["actor_id"], upload["actor_login"], upload["channel"]) == (
        sender_id, username, "rest"
    )
    run, = page.request.get(ref + "/runs").json()["items"]
    assert run["run_id"] == receipt.json()["items"][0]["run_id"]
    assert (run["requested_by"], run["requested_by_login"]) == (sender_id, username)


def test_g12_profile_key_lifecycle_and_password_rotation(page: Page):
    username, password, new_password = (
        "analyst-" + uuid4().hex,
        uuid4().hex,
        uuid4().hex,
    )
    assert (
        page.request.post(
            "/api/v1/users",
            headers=headers(page),
            data={"login": username, "password": password, "role": "analyst"},
        ).status
        == 201
    )
    page.get_by_role("button", name="Выйти").click()
    login(page, username, password)
    page.set_viewport_size({"width": 360, "height": 780})
    page.get_by_role("link", name="Профиль " + username).click()
    page.get_by_role("button", name="Создать ключ").click()
    dialog = page.get_by_role("dialog")
    dialog.get_by_label("Название ключа").fill("Тест REST")
    dialog.get_by_label("Срок действия").fill("7")
    dialog.get_by_role("button", name="Выпустить ключ").click()
    token = dialog.locator("code").inner_text()
    assert token
    bearer = {"Authorization": "Bearer " + token}
    assert page.request.get("/api/v1/files", headers=bearer).status == 200
    dialog.get_by_role("button", name="Готово").click()
    expect(page.locator("code.token")).to_have_count(0)
    page.reload()
    expect(page.get_by_text("Тест REST")).to_be_visible()
    assert token not in page.request.get("/api/v1/keys").text()
    responsive(page)
    page.get_by_role("button", name="Отозвать", exact=True).click()
    dialog.get_by_role("button", name="Отозвать ключ").click()
    expect(page.get_by_text("Отозван", exact=True)).to_be_visible()
    assert page.request.get("/api/v1/files", headers=bearer).status == 401
    before = issue_key(page)
    page.get_by_role("button", name="Сменить пароль").click()
    dialog.get_by_label("Текущий пароль").fill(password)
    dialog.get_by_label("Новый пароль").fill(new_password)
    dialog.get_by_role("button", name="Изменить пароль").click()
    expect(page.get_by_label("Логин", exact=True)).to_be_visible()
    assert page.request.get("/api/v1/auth/session").status == 401
    assert (
        page.request.get(
            "/api/v1/files", headers={"Authorization": "Bearer " + before}
        ).status
        == 401
    )
    login(page, username, new_password)
