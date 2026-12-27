"""Real HTTP requests against a disposable stack with its own dispatcher."""
import os

import pytest
from playwright.sync_api import sync_playwright

from fixtures.http_api import API
from fixtures.versions import publish_fixtures


@pytest.fixture(scope="module")
def api():
    assert os.environ["AFR_TESTING"] == "1"
    with sync_playwright() as engine:
        app = API(engine, "admin", os.environ["AFR_TEST_PASSWORD"])
        # Keep these samples and the initial-v1 run available after activation.
        app.initial = app.start(b"initial")
        app.samples = {data: app.upload(data)["sha256"] for data in (
            b"demo-config-1701", b"demo", b"other", b"zip", b"missing", b"exception"
        )}
        app.ids = publish_fixtures(app)
        yield app
        app.client.dispose()
