"""Archive search uses only inert fixtures in the disposable Compose project."""
import hashlib
import time
from uuid import uuid4

from playwright.sync_api import expect

from fixtures.versions import bind


def tab(page, label):
    page.get_by_role("link", name=label, exact=True).click()
    expect(page.locator('.search-tabs [aria-current="page"]')).to_have_text(label)


def submit(page):
    page.get_by_role("button", name="Найти", exact=True).click()
    return page.get_by_role("list", name="Совпадения")


def test_s15_browser(page, admin_api):
    api = admin_api
    content = b"safe text for browser"
    name = "<b>demo%_1701.txt"
    upload = api.client.post("/api/v1/files", headers=api.headers, multipart={
        "files": {"name": name, "mimeType": "text/plain", "buffer": content}
    })
    assert upload.status == 202
    item = upload.json()["items"][0]
    sha = hashlib.sha256(content).hexdigest()
    api.wait("runs", item["run_id"])
    before = api.get(f"files/{sha}/runs")
    graphs = api.get("graphs")
    page.get_by_role("link", name="Поиск", exact=True).click()
    page.get_by_label("Хеш файла", exact=True).fill(sha.upper())
    expect(submit(page)).to_contain_text(sha)
    tab(page, "Метаданные")
    page.get_by_label("Область", exact=True).select_option("uploads")
    page.get_by_label("Искать", exact=True).fill("%_1701")
    found = submit(page)
    expect(found).to_contain_text(name)
    expect(found.locator("b")).to_have_count(0)
    found.get_by_role("link", name="Открыть поступление").click()
    expect(page.get_by_role("heading", name="Выбранное поступление")).to_be_visible()
    page.get_by_role("link", name="К поиску", exact=True).click()
    expect(page.get_by_label("Искать", exact=True)).to_have_value("%_1701")
    expect(found).to_contain_text(sha)
    tab(page, "Результаты")
    page.get_by_label("Искать", exact=True).fill("<b>demo%_1701")
    submit(page)
    expect(page.get_by_text("Ничего не найдено.", exact=True)).to_be_visible()
    tab(page, "Проверить YARA")
    expect(page.get_by_label("Исходный текст", exact=True)).to_be_visible()
    assert "1701" not in page.url
    assert api.get(f"files/{sha}/runs") == before
    assert api.get("graphs") == graphs
    assert api.get(f"files/{sha}")["sha256"] == sha


def test_s09_provenance(page, api):
    gid, version = api.publish(bind("fork", api.ids))
    api.activate(gid, version)
    run = api.start(b"separate archive input")
    hits = api.post("search/query", scope="actions", query="equal", mode="exact",
                    filters={"run_id": run})["items"]
    assert len(hits) == 2
    assert len({h["artifact_id"] for h in hits}) == len({h["activation_id"] for h in hits}) == 2
    assert all(h["graph_id"] == gid and h["version"] == version for h in hits)
    page.get_by_role("link", name="Поиск", exact=True).click()
    tab(page, "Результаты")
    page.get_by_label("Искать", exact=True).fill("equal")
    page.get_by_label("Режим", exact=True).select_option("exact")
    results = submit(page)
    for h in hits:
        row = results.get_by_role("listitem").filter(has_text=h["artifact_id"])
        step = row.get_by_role("link", name="Открыть шаг")
        assert h["activation_id"] in step.get_attribute("href")
        expect(row.get_by_role("link", name="Узел в исполненной версии")).to_have_attribute(
            "href", f'#/graphs/{gid}/versions/{version}?run={run}&step={h["activation_id"]}&from=search')


def test_s10_s11_real_runner(page, api):
    # The second original emits the marker only in an Action result.
    source = 'def run(path, meta, prev):\n    return {"value": "DEMO_ALPHA"}'
    module = api.publish_source("modules", "only in output", source)
    graph = bind("fork", {**api.ids, "inspect": module})
    gid, version = api.publish(graph)
    api.activate(gid, version)
    sample = b"only DEMO_ALPHA here"
    api.start(sample)
    second = api.start(b"plain input")
    assert api.post("search/query", scope="actions", mode="exact", query="DEMO_ALPHA",
                    filters={"run_id": second})["items"]
    bad = api.call("POST", "search/yara", {"source": "rule broken { condition: }"}, status=422)
    assert bad["code"] == "yara_syntax"
    body = {"source": 'rule DemoBytes { strings: $d = "DEMO_ALPHA" condition: $d }'}
    key = uuid4().hex
    job = api.call("POST", "search/yara", body, key=key, status=202)["job_id"]
    api.upload(b"late DEMO_ALPHA")
    assert api.call("POST", "search/yara", body, key=key, status=202)["job_id"] == job
    api.call("POST", "search/yara", {"source": "rule other { condition: true }"}, key=key, status=409)
    path = "search/yara/" + job
    deadline = time.monotonic() + 120
    while api.get(path)["remaining"]:
        assert time.monotonic() < deadline
        time.sleep(.25)
    summary = api.get(path)
    assert summary["matched"] == 1 and summary["errors"] == 0
    hit, = api.get(path + "/results?outcome=match")["items"]
    assert hit["sha256"] == hashlib.sha256(sample).hexdigest()
    assert hit["rules"] == ["DemoBytes"]
    saved, = api.post("search/query", scope="scans", query="DemoBytes", mode="exact")["items"]
    assert saved["scan_kind"] == "archive" and saved["job_id"] == job
    page.get_by_role("link", name="Поиск", exact=True).click()
    tab(page, "Результаты")
    page.get_by_label("Область", exact=True).select_option("scans")
    page.get_by_label("Искать", exact=True).fill("DemoBytes")
    submit(page).get_by_role("link", name="Открыть проверку").click()
    expect(page.get_by_role("heading", name="Проверка YARA · Завершена")).to_be_visible()
    page.reload()
    expect(page.get_by_text("DemoBytes", exact=True)).to_be_visible()
