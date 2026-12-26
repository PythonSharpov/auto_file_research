"""Real HTTP requests against a disposable stack with its own dispatcher."""
import hashlib
import os
import time
from uuid import uuid4

import pytest
from playwright.sync_api import sync_playwright

from fixtures.versions import publish_fixtures


class API:
    def __init__(self, engine, login, password):
        self.engine = engine
        self.client = engine.request.new_context(base_url=os.environ["AFR_URL"])
        self.headers = {"Origin": os.environ["AFR_URL"]}
        session = self.post("auth/login", login=login, password=password)
        self.headers["X-CSRF-Token"] = session["csrf_token"]
        self.active = ""

    def call(self, method, path, body=None, *, status=None, key=None):
        headers = self.headers.copy()
        if key:
            headers["Idempotency-Key"] = key
        res = self.client.fetch("/api/v1/" + path, method=method, headers=headers, data=body)
        assert (res.ok if status is None else res.status == status), (
            method, path, res.status, res.text()[:1500]
        )
        return res.json()

    def post(self, path, /, **body):
        return self.call("POST", path, body)

    def get(self, path):
        return self.call("GET", path)

    def wait(self, resource, ident, expected="succeeded"):
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            value = self.get(f"{resource}/{ident}")
            if value["status"] in ("failed", "cancelled", "succeeded"):
                assert value["status"] == expected, value
                return value
            time.sleep(.25)
        pytest.fail(f"{resource}/{ident} did not finish in two minutes")

    def upload(self, data, bearer=None):
        headers = {"Authorization": f"Bearer {bearer}"} if bearer else self.headers
        res = self.client.post("/api/v1/files", headers=headers, multipart={
            "files": {"name": "sample.bin", "mimeType": "application/octet-stream", "buffer": data}
        })
        assert res.status == 202, res.status
        item = res.json()["items"][0]
        assert item["sha256"] == hashlib.sha256(data).hexdigest()
        return item

    def publish_source(self, resource, name, source, purpose="action", **extra):
        if resource == "modules":
            extra.update(environment=self.environment, purpose=purpose)
        rid = self.post(resource, name=name, source=source, **extra)["id"]
        check = self.post(f"{resource}/{rid}/validate")
        self.wait("trials", check["operation_id"])
        self.post(f"{resource}/{rid}/publish")
        return rid

    def draft(self, document, resource="graphs"):
        return self.post(resource, name=f"engine-{uuid4().hex}", document=document)["id"]

    def publish(self, document, resource="graphs", **options):
        gid = self.draft(document, resource)
        version = self.post(f"{resource}/{gid}/publish", revision=1, **options)
        return gid, version["version_id"]

    def activate(self, gid, version):
        self.post(f"graphs/{gid}/versions/{version}/activate", expected_version_id=self.active)
        self.active = version

    def preview(self, gid, sha, revision=1, expected="succeeded"):
        p = self.post("previews", graph_id=gid, revision=revision, sha256=sha)
        return self.wait("previews", p["id"], expected)

    def start(self, data, expected="succeeded"):
        item = self.upload(data)
        assert item["status"] == "new"
        return self.wait("runs", item["run_id"], expected)["run_id"]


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
