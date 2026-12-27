"""Chromium and HTTP sessions for the disposable editor stack."""

import os

import pytest
from playwright.sync_api import expect, sync_playwright

from fixtures.http_api import API
from fixtures.versions import publish_fixtures


@pytest.fixture(scope="session")
def playwright_engine():
    assert os.environ.get("AFR_TESTING") == "1", "Use the temporary test stack."
    with sync_playwright() as engine:
        yield engine


@pytest.fixture(scope="session")
def browser(playwright_engine):
    browser = playwright_engine.chromium.launch(executable_path=os.getenv("CHROME_PATH") or None)
    yield browser
    browser.close()


@pytest.fixture(scope="session")
def admin_api(playwright_engine):
    client = API(playwright_engine, "admin", os.environ["AFR_TEST_PASSWORD"])
    cards = client.get("graphs")["items"]
    if cards:
        client.active = cards[0]["active_version_id"] or ""
    yield client
    client.client.dispose()


@pytest.fixture(scope="session")
def api(admin_api):
    admin_api.ids = publish_fixtures(admin_api)
    return admin_api


@pytest.fixture
def signed_in(browser):
    contexts = []
    errors = []

    def open_session(login, password, path="/", viewport=None):
        context = browser.new_context(
            base_url=os.environ["AFR_URL"],
            locale="ru-RU",
            viewport=viewport or {"width": 1366, "height": 900},
        )
        contexts.append(context)
        page = context.new_page()
        page.on("pageerror", lambda exc: errors.append(str(exc)))
        page.goto(path)
        page.get_by_label("Логин", exact=True).fill(login)
        page.get_by_label("Пароль", exact=True).fill(password)
        page.get_by_role("button", name="Войти", exact=True).click()
        return page

    yield open_session

    for context in contexts:
        context.close()
    assert not errors


@pytest.fixture
def page(signed_in):
    page = signed_in("admin", os.environ["AFR_TEST_PASSWORD"])
    expect(page.get_by_role("heading", name="Конвейер", exact=True)).to_be_visible(timeout=15000)
    return page
