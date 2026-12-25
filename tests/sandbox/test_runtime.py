"""Integration checks with a real, independent Docker runner and inert samples."""
import hashlib
import io
import os
import time
import zipfile

import pytest
from playwright.sync_api import sync_playwright


class Runtime:
    def __init__(self, client):
        self.client = client
        response = client.post("/api/v1/auth/login", data={
            "login": "admin", "password": os.environ["AFR_TEST_PASSWORD"]
        }, headers={"Origin": os.environ["AFR_URL"]})
        assert response.ok
        self.headers = {"Origin": os.environ["AFR_URL"], "X-CSRF-Token": response.json()["csrf_token"]}
        self.sha = self.upload(b"abc")

    def upload(self, data):
        res = self.client.post("/api/v1/files", headers=self.headers, multipart={
            "files": {"name": "sample.bin", "mimeType": "application/octet-stream", "buffer": data}
        })
        assert res.ok, res.status
        return res.json()["items"][0]["sha256"]

    def post(self, path, **body):
        res = self.client.post("/api/v1/" + path, data=body, headers=self.headers)
        assert res.ok, (path, res.text())
        return res.json()

    def wait(self, operation, error=""):
        for _ in range(600):
            res = self.client.get("/api/v1/trials/" + operation["operation_id"])
            assert res.ok, res.status
            obj = res.json()
            if obj["status"] in ("failed", "cancelled", "succeeded"):
                assert obj["error_code"] == error, obj
                return obj["result"]
            time.sleep(.5)
        pytest.fail("operation deadline")

    def module(self, statement, purpose="action", **extra):
        src = "def run(path, meta, prev):\n    " + statement.replace("\n", "\n    ")
        return self.post("modules", name="fixture", source=src, purpose=purpose,
                         environment=self.env, **extra)["id"]

    def trial(self, kind, error="", **data):
        data.setdefault("sha256", self.sha)
        return self.wait(self.post("trials", kind=kind, **data), error)


@pytest.fixture(scope="module")
def rt():
    assert os.environ["AFR_TESTING"] == "1"
    with sync_playwright() as engine:
        client = engine.request.new_context(base_url=os.environ["AFR_URL"])
        api = Runtime(client)
        runtime = api.post("runtimes", name="Python 3.12", python="3.12")
        build = api.post("environments", name="Dates", python="3.13",
                         requirements="python-dateutil==2.9.0.post0")
        assert api.wait(runtime)["payload"]["python"].startswith("3.12.")
        lock = api.wait(build)["payload"]
        assert lock["python"].startswith("3.13.") and "six==1.17.0" in lock["wheels"]
        api.env = build["id"]
        api.bare = runtime["id"]
        yield api
        client.dispose()


def test_versions_context_and_isolation(rt):
    assert rt.client.get("/health/live").ok
    source = """import os, socket, dateutil
assert not os.path.exists('/var/run/docker.sock')
assert not os.path.exists('/data')
assert not any(k.startswith('AFR_') or k=='DATABASE_URL' for k in os.environ)
try:
    open(path, 'ab')
    raise AssertionError('writable input')
except OSError:
    pass
try:
    socket.create_connection(('127.0.0.1', 80), timeout=1)
    raise AssertionError('network reachable')
except OSError:
    pass
return [open(path,'rb').read().decode(), meta['sha256'], prev[0]['value']]"""
    revision = rt.module(source)
    rt.wait(rt.post(f"modules/{revision}/validate"))
    saved = rt.post(f"modules/{revision}/publish")
    second = rt.module("return 'second'", entry_id=saved["entry_id"])
    rt.wait(rt.post(f"modules/{second}/validate"))
    rt.post(f"modules/{second}/publish")
    prev = dict(artifact_id="a", activation_id="b", node_id="c", instance_path=[],
                module_id="demo", module_version=1, kind="json", value={"n": 2})
    output = rt.trial("action", revision=revision, previous_results=[prev])
    assert output["payload"]["result"]["value"] == ["abc", rt.sha, {"n": 2}]
    assert rt.trial("action", revision=second)["payload"]["result"] == {"kind": "text", "value": "second"}
    history = rt.client.get(f"/api/v1/files/{rt.sha}/runs").json()
    assert len(history["items"]) == 1
    bare = rt.post("modules", name="bare", environment=rt.bare, purpose="action",
                   source="def run(*a):\n    import dateutil\n    return True")
    rt.trial("action", "module_error", revision=bare["id"])


@pytest.mark.parametrize("expr,route", [
    ("True", "Match"), ("False", "Default"), ("'zip'", "zip"), ("1", ""), ("'missing'", "")
])
def test_condition(rt, expr, route):
    rev = rt.module("return " + expr, "condition", routes=["zip"])
    out = rt.trial("condition", "" if route else "invalid_result", revision=rev)
    if route:
        assert out["payload"]["route"] == route


def test_limits(rt):
    for statement, error in [
        ("return float('nan')", "invalid_result"),
        ("return 'x' * 1100000", "output_limit"),
        ("import time\ntime.sleep(30)", "timeout"),
        ("return len(bytearray(300 * 1024 * 1024))", "memory_limit"),
    ]:
        rt.trial("action", error, revision=rt.module(statement))
    out = rt.trial("action", revision=rt.module("print('x'*80000)\nreturn {'mode':'replace'}"))
    assert out["payload"]["mode"] == "keep" and len(out["logs"]) <= 65536
    out = rt.trial("action", revision=rt.module("from afr_sdk import ArtifactBatch\nreturn ArtifactBatch(None)"))
    assert out["payload"]["mode"] == "replace" and out["payload"]["items"] == []


def test_yara(rt):
    rule = 'rule demo { strings: $a = "abc" condition: $a }'
    ids = [rt.post("rules", name=f"rule{i}", source=rule)["id"] for i in range(2)]
    out = rt.trial("yara", rules=ids, policy="ALL")["payload"]
    assert out["route"] == "Match" and out["matches"] == [{"id": i, "rules": ["demo"]} for i in ids]
    rt.trial("yara", "yara_syntax", source="rule bad { condition: }")
    rt.trial("yara", "yara_syntax", source='include "bad.yar"')
    assert rt.trial("yara", source="rule miss { condition: false }")["payload"]["route"] == "Default"


def archive(*items):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        for name, value in items:
            z.writestr(name, value)
    return buf.getvalue()


def test_zip(rt):
    inner = archive(("a.txt", b"abc"), ("a.txt", b"abc"))
    sha = rt.upload(archive(("sub.zip", inner)))
    items = rt.trial("zip_recursive", sha256=sha)["payload"]["items"]
    assert len(items) == 3 and not items[0]["emit"]
    for i, item in enumerate(items[1:], 1):
        assert item["ordinal"] == i and item["slot"] == f"part{i}"
        assert item["parent_slot"] == "part0" and item["sha256"] == hashlib.sha256(b"abc").hexdigest()
    assert rt.trial("zip_recursive", sha256=sha)["payload"]["items"] == items
    assert len(rt.trial("zip", sha256=sha)["payload"]["items"]) == 1
    rt.trial("zip", "invalid_zip", sha256=rt.upload(archive(("../bad", b"abc"))))


def test_cancel(rt):
    slow = rt.module("import time\ntime.sleep(8)\nreturn True")
    job = rt.post("trials", sha256=rt.sha, kind="action", revision=slow)
    time.sleep(2)
    rt.post("trials/" + job["operation_id"] + "/cancel")
    rt.wait(job, "cancelled")
    assert rt.trial("action", revision=rt.module("return 42"))["payload"]["result"]["value"] == 42
