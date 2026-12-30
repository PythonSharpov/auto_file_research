"""Integration checks with a real, independent Docker runner and inert samples."""
import hashlib
import io
import os
import socket
import time
import zipfile

import pytest
from playwright.sync_api import expect, sync_playwright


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
        api.engine = engine
        yield api
        client.dispose()


def test_library_ui(rt):
    browser = rt.engine.chromium.launch()
    page = browser.new_page(base_url=os.environ["AFR_URL"], locale="ru-RU")
    errors = []
    page.on("pageerror", lambda exc: errors.append(str(exc)))
    page.goto("/")
    page.get_by_label("Логин", exact=True).fill("admin")
    page.get_by_label("Пароль", exact=True).fill(os.environ["AFR_TEST_PASSWORD"])
    button = lambda name: page.get_by_role("button", name=name, exact=True)
    button("Войти").click()
    page.get_by_role("link", name="Окружения", exact=True).click()
    button("Python 3.13").click()
    button("Установить Python 3.13").click()
    result = page.locator(".library-output")
    expect(result).to_contain_text("3.13.", timeout=90000)
    button("Новая запись").click()
    button("Python 3.12").click()
    page.locator("input[type=file]").set_input_files({
        "name": "requirements.txt", "mimeType": "text/plain", "buffer": b"packaging==25.0\r\n"
    })
    expect(page.get_by_label("Название", exact=True)).to_have_value("requirements")
    # Q09. A conflicting pin fails deterministically before the installer starts.
    button("packaging==24.2").click()
    with page.expect_response(lambda r: r.request.method == "POST" and
                              r.url.endswith("/api/v1/environments")) as refused:
        button("Собрать окружение").click()
    assert refused.value.status == 422 and refused.value.json()["code"] == "requirements"
    alert = page.locator(".lib-content").get_by_role("alert")
    expect(alert).to_contain_text("Строка 2. Конфликт версий пакета.")
    page.once("dialog", lambda prompt: prompt.accept())
    page.locator("input[type=file]").set_input_files({
        "name": "requirements.txt", "mimeType": "text/plain", "buffer": b"packaging==25.0\r\n"
    })
    expect(alert).to_have_count(0)
    button("Собрать окружение").click()
    expect(result).to_contain_text("packaging==25.0", timeout=90000)
    page.get_by_role("link", name="Модули", exact=True).click()
    expect(page.get_by_role("heading", name="Новый модуль")).to_be_visible()
    page.locator("input[type=file]").set_input_files({
        "name": "first.py", "mimeType": "text/plain",
        "buffer": b"def run(file_path, metadata, previous_results):\r\n    import packaging\r\n    return packaging.__version__\r\n"
    })
    expect(page.get_by_label("Название", exact=True)).to_have_value("first")
    expect(page.locator(".cm-content")).to_contain_text("import packaging")
    page.get_by_label("Версия окружения").select_option(label="requirements · v1 · 3.12." +
        rt.client.get("/api/v1/runtimes/" + rt.bare).json()["manifest"]["python"].split(".")[-1])
    button("Сохранить черновик").click()
    button("Проверить").click()
    button("Опубликовать").click(timeout=30000)
    expect(page.get_by_text("Опубликовано", exact=True)).to_be_visible()
    page.get_by_label("Образец из архива").fill(rt.sha)
    button("Запустить пробу").click()
    expect(result).to_contain_text('"value": "25.0"', timeout=30000)
    # Same Python version, no requirements. Never rely on an arbitrary import error.
    bare = rt.post("modules", name="bare packaging probe", environment=rt.bare, purpose="action",
                   source="""def run(path, meta, prev):
    import importlib.util
    return importlib.util.find_spec('packaging') is None""")
    assert rt.trial("action", revision=bare["id"])["payload"]["result"]["value"] is True
    page.get_by_role("link", name="Правила", exact=True).click()
    expect(page.get_by_role("heading", name="Новое правило YARA")).to_be_visible()
    src = b"rule alpha {\r\n    condition: true\r\n}\r\n"
    page.locator("input[type=file]").set_input_files({
        "name": "alpha.yar", "mimeType": "text/plain", "buffer": src
    })
    expect(page.get_by_label("Название", exact=True)).to_have_value("alpha")
    with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/api/v1/rules")) as created:
        button("Сохранить черновик").click()
    rid = created.value.json()["id"]
    assert rt.client.get("/api/v1/rules/" + rid).json()["source"].encode() == src
    expect(page.get_by_role("heading", name="alpha · v1")).to_be_visible()
    page.set_viewport_size({"width": 360, "height": 780})
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")
    browser.close()
    assert not errors


def test_versions_context_and_isolation(rt):
    # Resolve and contact the very same local service from the test network.
    address = socket.gethostbyname("api")
    assert rt.client.get(f"http://{address}:8000/health/live").ok
    source = f"""import os, socket, dateutil
assert not os.path.exists('/var/run/docker.sock')
assert not os.path.exists('/data')
assert not any(k.startswith('AFR_') or k=='DATABASE_URL' for k in os.environ)
try:
    open(path, 'ab')
    raise AssertionError('writable input')
except OSError:
    pass
try:
    socket.create_connection(('{address}', 8000), timeout=1)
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
    broken = rt.post("rules", name="invalid", source="rule bad { condition: }")["id"]
    diagnostic = rt.trial("yara", "yara_syntax", rules=[ids[0], broken])
    assert diagnostic["rule_id"] == broken and "payload" not in diagnostic
    rt.trial("yara", "yara_syntax", source='include "bad.yar"')
    assert rt.trial("yara", source="rule miss { condition: false }")["payload"]["route"] == "Default"


def test_q05_invalid_yara_cannot_publish(rt):
    rid = rt.post("rules", name="Broken rule", source="rule invalid { condition: }")["id"]
    path = f"rules/{rid}"
    diagnostic = rt.wait(rt.post(path + "/validate"), "yara_syntax")
    assert diagnostic["rule_id"] == rid
    response = rt.client.post(f"/api/v1/{path}/publish", headers=rt.headers)
    assert response.status == 409
    card = rt.client.get(f"/api/v1/{path}").json()
    assert card["status"] == "failed" and card["error_code"] == "yara_syntax"
    assert not card["published"]


def test_yara_deadline(rt):
    # A finite scan over the same three inert bytes. Limit comes from the
    # matching adapter (8 s) or the enclosing single-CPU container (15 s).
    source = """rule bounded {
        condition:
            for all i in (1..2000000000) : (uint8(i % filesize) < 128)
    }"""
    result = rt.trial("yara", "yara_timeout", source=source)
    assert "payload" not in result


def archive(*items):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        for name, value in items:
            z.writestr(name, value)
    return buf.getvalue()


@pytest.mark.filterwarnings("ignore:Duplicate name:UserWarning")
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


def test_concurrent_operations(rt):
    slow = rt.module("import time\ntime.sleep(4)\nreturn 'slow'")
    first = rt.post("trials", sha256=rt.sha, kind="action", revision=slow)
    second = rt.post("environments", name="parallel", python="3.12",
                     requirements="packaging==24.2")
    third = rt.post("trials", sha256=rt.sha, kind="yara",
                    source="rule fast { condition: true }")
    assert len({op["operation_id"] for op in (first, second, third)}) == 3
    assert rt.wait(first)["payload"]["result"]["value"] == "slow"
    assert "packaging==24.2" in rt.wait(second)["payload"]["wheels"]
    assert rt.wait(third)["payload"]["route"] == "Match"


def test_invalid_module_cannot_publish(rt):
    broken = rt.post("modules", name="bad signature", purpose="condition",
                     source="def run(): return True", environment=rt.env)["id"]
    rt.wait(rt.post(f"modules/{broken}/validate"), "invalid_signature")
    result = rt.client.post(f"/api/v1/modules/{broken}/publish", headers=rt.headers)
    assert result.status == 409


def test_zip_boundaries(rt):
    for count, code in [(100, ""), (101, "output_limit")]:
        sha = rt.upload(archive(*[(str(i), b"") for i in range(count)]))
        result = rt.trial("zip", code, sha256=sha)
        if not code:
            assert len(result["payload"]["items"]) == count
    nested = b"abc"
    for _ in range(5):
        nested = archive(("child", nested))
    out = rt.trial("zip_recursive", sha256=rt.upload(nested))
    assert out["payload"]["items"][-1]["depth"] == 5
    rt.trial("zip_recursive", "output_limit", sha256=rt.upload(archive(("next", nested))))
    for name in ("/root/file", "C:\\outside", "dir/../outside"):
        rt.trial("zip", "invalid_zip", sha256=rt.upload(archive((name, b"abc"))))
    bad = bytearray(archive(("item", b"abc")))
    bad[14] ^= 1  # local CRC no longer matches the directory
    rt.trial("zip", "invalid_zip", sha256=rt.upload(bytes(bad)))


def test_cancel(rt):
    slow = rt.module("import time\ntime.sleep(8)\nreturn True")
    job = rt.post("trials", sha256=rt.sha, kind="action", revision=slow)
    time.sleep(2)
    rt.post("trials/" + job["operation_id"] + "/cancel")
    rt.wait(job, "cancelled")
    assert rt.trial("action", revision=rt.module("return 42"))["payload"]["result"]["value"] == 42
