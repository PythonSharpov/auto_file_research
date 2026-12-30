"""Q04, Q11, Q14. Run in an empty stack, followed by test_restore after restart."""
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import time
from uuid import uuid4

from playwright.sync_api import expect

from acceptance.samples import A, B, C, ALPHA, BETA
from editor.conftest import admin_api, browser, page, playwright_engine, signed_in
from editor.test_editor import viewport


EVIDENCE = Path("/evidence")
SHA = {label: hashlib.sha256(data).hexdigest() for label, data in zip("ABC", (A, B, C))}
CONFIG = "demo-config-1701"
SOURCES = {
    "rule-a": ALPHA,
    "rule-b": BETA,
    "route": """def run(path, meta, prev):
    data = open(path, 'rb').read()
    if data == b'DEMO_ALPHA':
        return 'alpha'
    return data == b'DEMO_ALPHA DEMO_BETA'""",
    "extract": """def run(path, meta, prev):
    import hashlib
    assert hashlib.sha256(open(path, 'rb').read()).hexdigest() == meta['sha256']
    assert not prev
    return {'config': 'demo-config-1701'}""",
    "confirm": """def run(path, meta, prev):
    assert len(prev) == 1 and prev[0]['kind'] == 'json'
    return 'confirmed ' + prev[0]['value']['config']""",
}


def button(page, title):
    return page.get_by_role("button", name=title, exact=True)


def visit(page, title):
    page.bring_to_front()
    page.get_by_role("link", name=title, exact=True).click()


def submit(page, endpoint, click, method="POST"):
    with page.expect_response(lambda r: r.request.method == method and
                              r.url.endswith("/api/v1/" + endpoint)) as response:
        click()
    assert response.value.ok, (endpoint, response.value.status)
    return response.value.json()


def users(admin, signed_in):
    visit(admin, "Пользователи")
    sessions = {}
    for login, role in (("read", "viewer"), ("one", "analyst"), ("two", "analyst"), ("edit", "editor")):
        password = uuid4().hex
        button(admin, "Добавить пользователя").click()
        dialog = admin.get_by_role("dialog")
        dialog.locator('input[name="login"]').fill(login)
        dialog.locator("select").select_option(role)
        dialog.locator('input[name="password"]').fill(password)
        created = submit(admin, "users", button(dialog, "Создать пользователя").click)
        expect(dialog).to_have_count(0)
        tab = signed_in(login, password)
        expect(tab.get_by_role("link", name="Профиль " + login)).to_be_visible()
        user = tab.request.get("/api/v1/auth/session").json()["user"]
        assert (user["id"], user["role"]) == (created["id"], role)
        sessions[login] = tab
        admin.bring_to_front()
    admin.screenshot(path=EVIDENCE / "guide-users.png")
    return sessions


def library(api, admin, editor):
    visit(admin, "Окружения")
    button(admin, "Python 3.13").click()
    runtime = submit(admin, "runtimes", button(admin, "Установить Python 3.13").click)
    expect(admin.locator(".library-output")).to_contain_text("3.13.", timeout=150000)
    admin.screenshot(path=EVIDENCE / "guide-runtime.png")
    ids = {"runtime": runtime["id"]}
    for section, title, suffix in (("rules", "Правила", ".yar"), ("modules", "Модули", ".py")):
        visit(editor, title)
        drafts = {}
        for name, source in SOURCES.items():
            if name.startswith("rule-") != (section == "rules"):
                continue
            button(editor, "Новая запись").click()
            editor.locator("input[type=file]").set_input_files({
                "name": name + suffix, "mimeType": "text/plain", "buffer": source.encode()
            })
            expect(editor.get_by_label("Название", exact=True)).to_have_value(name)
            if section == "modules":
                editor.get_by_label("Версия окружения").select_option(runtime["id"])
                if name == "route":
                    editor.locator(".lib-content").get_by_label("Назначение").select_option("condition")
                    editor.get_by_label("Маршруты через запятую").fill("alpha")
            rid = submit(editor, section, button(editor, "Сохранить черновик").click)["id"]
            assert api.get(f"{section}/{rid}")["source"] == source
            submit(editor, f"{section}/{rid}/validate", button(editor, "Проверить").click)
            expect(editor.locator(".library-output")).to_contain_text("Завершено", timeout=60000)
            if name in ("rule-a", "extract"):
                editor.screenshot(path=EVIDENCE / f"guide-{name}.png")
            drafts[name] = rid
        visit(admin, title)
        for name, rid in drafts.items():
            admin.locator(".lib-list button").filter(has_text=name).click()
            expect(admin.get_by_role("heading", name=name + " · v1", exact=True)).to_be_visible()
            submit(admin, f"{section}/{rid}/publish", button(admin, "Опубликовать").click)
            expect(admin.locator(".lib-content").get_by_text("Опубликовано", exact=True)).to_be_visible()
            ids[name] = rid
    return ids


def create(editor, resource, name):
    editor.bring_to_front()
    editor.goto("/#/" + resource)
    button(editor, "Новая группа" if resource == "groups" else "Новый граф").click()
    title = editor.get_by_label("Название", exact=True)
    title.fill(name)
    ident = submit(editor, resource, lambda: title.press("Enter"))["id"]
    expect(editor.locator(".graph-screen-heading p")).to_have_text(name)
    return f"{resource}/{ident}"


def add(editor, kind, name):
    button(editor.locator(".graph-palette"), kind).press("Enter")
    label = editor.get_by_label("Имя узла", exact=True)
    expect(label).to_have_value(kind)
    label.fill(name)
    return editor.locator(".graph-inspector-title code").inner_text()


def connect(editor, **targets):
    for port, target in targets.items():
        editor.get_by_label("Цель " + port, exact=True).select_option(label=target + " · без области")


def publish(editor, admin, path):
    submit(editor, path + "/draft", button(editor, "Сохранить").click, "PUT")
    expect(button(editor, "Сохранить")).to_be_disabled()
    admin.bring_to_front()
    admin.goto("/#/" + path)
    version = submit(admin, path + "/publish", button(admin, "Опубликовать").click)["version_id"]
    expect(admin.get_by_label("Ревизия графа", exact=True)).to_have_value(version)
    if path.startswith("graphs/"):
        button(admin, "Активировать").click()
        submit(admin, f"{path}/versions/{version}/activate", button(admin, "Подтвердить активацию").click)
        expect(button(admin, "Активировать")).to_have_count(0)
    return version


def graph(editor, admin, ids):
    group = create(editor, "groups", "Configuration")
    editor.get_by_text("Выходы группы", exact=True).click()
    for port in ("done", "failed"):
        output = editor.get_by_label("Имя выхода группы")
        output.fill(port)
        output.press("Enter")
        expect(output).to_have_value("")
        add(editor, "Возврат", port)
        editor.get_by_label("Выход группы").select_option(port)
    # Build backwards from the two returns. The first non-return becomes entry
    # automatically, then designate the extractor before linking it to confirm.
    add(editor, "Действие", "confirm")
    editor.get_by_label("Версия модуля").select_option(ids["confirm"])
    connect(editor, Next="done", Error="failed")
    add(editor, "Действие", "extract")
    editor.get_by_label("Версия модуля").select_option(ids["extract"])
    button(editor, "Сделать входом группы").click()
    connect(editor, Next="confirm", Error="failed")
    ids["group"] = publish(editor, admin, group)

    path = create(editor, "graphs", "Golden")
    add(editor, "Завершение", "success")
    add(editor, "Завершение", "failure")
    editor.get_by_label("Исход").select_option("failure")
    for route in ("alpha", "Match"):
        ids[route] = add(editor, "Группа", route)
        editor.get_by_label("Версия группы").select_option(ids["group"])
        connect(editor, done="success", failed="failure")
    add(editor, "Условие Python", "route")
    editor.get_by_label("Версия модуля").select_option(ids["route"])
    connect(editor, alpha="alpha", Match="Match", Default="success", Error="failure")
    ids["gate"] = add(editor, "Условие YARA", "gate")
    for rule in ("rule-a", "rule-b"):
        editor.get_by_label("Опубликованное правило").select_option(ids[rule])
        button(editor.locator(".graph-inspector-content"), "Добавить").click()
    connect(editor, Match="route", Default="success", Error="failure")
    button(editor, "Старт Включён").click()
    connect(editor, Next="gate")
    button(editor, "Упорядочить схему").click()
    ids["graph"] = path
    ids["ANY"] = publish(editor, admin, path)
    expect(admin.locator(".react-flow__edge")).to_have_count(12)
    size = admin.viewport_size
    admin.set_viewport_size({"width": 1760, "height": 1024})
    button(admin, "Скрыть панели").click()
    admin.wait_for_function("() => document.querySelector('.graph-canvas').clientWidth > 1580")
    button(admin.locator(".graph-stage-heading"), "Вписать схему").click()
    viewport(admin)
    # Padding must leave room for the visible handles on both sides.
    assert admin.evaluate("""() => {
        const canvas = document.querySelector('.graph-canvas').getBoundingClientRect();
        const nodes = [...document.querySelectorAll('.react-flow__node')];
        return nodes.length === 7 && nodes.every(node => {
            const r = node.getBoundingClientRect();
            return r.width > 145 && r.left > canvas.left + 5 && r.right < canvas.right - 5
                && r.top > canvas.top + 5 && r.bottom < canvas.bottom - 5;
        });
    }""")
    admin.screenshot(path=EVIDENCE / "golden-graph.png", animations="disabled")
    button(admin, "Показать панели").click()
    admin.set_viewport_size(size)


def upload_web(tab):
    visit(tab, "Архив")
    reply = submit(tab, "files", lambda: tab.locator("input[type=file]").set_input_files(
        {"name": "A.txt", "mimeType": "text/plain", "buffer": A}))
    expect(tab.get_by_text("Новый", exact=True)).to_be_visible()
    tab.screenshot(path=EVIDENCE / "guide-upload.png")
    return reply["items"][0]["run_id"]


def upload_rest(tab, name, data, token, key):
    r = tab.request.post("/api/v1/files", headers={
        "Idempotency-Key": key, "Authorization": "Bearer " + token,
    }, multipart={"files": {"name": name, "mimeType": "text/plain", "buffer": data}})
    assert r.status == 202
    return r.json()


def upload_inbox(api):
    target = Path(os.environ["AFR_INBOX"]) / "C.txt"
    part = target.with_suffix(".part")
    part.write_bytes(C)
    part.rename(target)
    target.with_name("C.txt.ready").touch()
    deadline = time.monotonic() + 45
    while time.monotonic() < deadline:
        for item in api.get("files")["items"]:
            if item["sha256"] == SHA["C"]:
                return item["latest_run"]["run_id"]
        time.sleep(.25)
    raise AssertionError("C did not arrive via watcher")


def verify_run(api, viewer, ids, run, sample, mode):
    end = time.monotonic() + 120
    while True:
        state = api.get(f"runs/{run}")
        if state["status"] in ("failed", "succeeded", "cancelled") or time.monotonic() >= end:
            break
        time.sleep(.25)
    steps = api.get(f"runs/{run}/steps")["items"]
    if state["status"] != "succeeded":
        (EVIDENCE / "last-run.json").write_text(json.dumps({"state": state, "steps": steps}))
        raise AssertionError(f"Run {run}: {state['status']} {state['error_code']}")
    assert state["sha256"] == SHA[sample] and state["version"] == ids[mode]
    route = {"A": "alpha", "C": "Match"}.get(sample) if mode == "ANY" or sample == "C" else None
    ports = [("Start", "Next"), ("YaraCondition", "Match" if route else "Default")]
    if route:
        ports += [("PythonCondition", route), ("Group", "Enter"), ("Action", "Next"),
                  ("Action", "Next"), ("Return", "done")]
        assert steps[2]["module_id"] == ids["route"]
        assert steps[3]["node_id"] == ids[route]
        assert all(s["instance_path"] == [ids[route]] for s in steps[4:7])
    assert [(s["kind"], s["port"]) for s in steps] == ports + [("End", "")]
    assert steps[1]["output"]["policy"] == mode
    results = api.get(f"runs/{run}/results")["items"]
    wanted = [(ids["extract"], "json", {"config": CONFIG}),
              (ids["confirm"], "text", "confirmed " + CONFIG)] if route else []
    assert [(r["module_id"], r["kind"], r["value"]) for r in results] == wanted
    viewer.bring_to_front()
    viewer.goto(f"/#/files/{SHA[sample]}?run={run}")
    timeline = viewer.locator(".graph-timeline")
    expect(timeline.locator(".step-name strong")).to_have_text([s["node_id"] for s in steps])
    button(viewer, "Результаты действий").click()
    if route:
        values = timeline.locator(".action-value pre")
        expect(values).to_have_count(2)
        assert json.loads(values.first.inner_text()) == wanted[0][2]
        assert values.last.inner_text() == wanted[1][2]
        expect(timeline.locator(".action-value strong")).to_have_text(
            [f"{r['node_id']} · {r['module_name']} v1" for r in results])
    else:
        expect(viewer.get_by_text("Нет результатов действий.", exact=True)).to_be_visible()
    return {"state": state, "steps": steps, "results": results}


def query(api, **params):
    result = api.post("search/query", **params)
    assert not result["building"] and not result["next_cursor"]
    return result["items"]


def search(api, ids, viewer):
    for algorithm in ("md5", "sha1", "sha256"):
        digest = hashlib.new(algorithm, A, usedforsecurity=False).hexdigest()
        hit, = api.post("search/hashes", hash=digest)["items"]
        assert hit["sha256"] == SHA["A"]
    api.call("POST", "search/hashes", {"hash": SHA["A"][:12]}, status=422)
    invalid = api.call("POST", "search/yara", {"source": "rule bad { condition: }"}, status=422)
    assert invalid["code"] == "yara_syntax"
    job = api.call("POST", "search/yara", {"source": ALPHA}, key=uuid4().hex, status=202)["job_id"]
    path = f"search/yara/{job}"
    deadline = time.monotonic() + 120
    while api.get(path)["remaining"]:
        assert time.monotonic() < deadline, api.get(path)
        time.sleep(.25)
    summary = api.get(path)
    assert (summary["total"], summary["matched"], summary["unmatched"]) == (3, 2, 1)
    assert {r["sha256"] for r in api.get(path + "/results?outcome=match")["items"]} == {SHA["A"], SHA["C"]}
    hits = query(api, scope="actions", mode="literal", query="confirmed")
    assert len(hits) == 2 and {r["sha256"] for r in hits} == {SHA["A"], SHA["C"]}
    fuzzy = query(api, scope="actions", mode="fuzzy", threshold=.45, query="demo-confg-1701")
    assert Counter((r["sha256"], r["module_id"]) for r in fuzzy) == Counter(
        (SHA[s], ids[m]) for s in ("A", "C") for m in ("extract", "confirm"))
    visit(viewer, "Поиск")
    visit(viewer, "Результаты")
    viewer.get_by_label("Режим", exact=True).select_option("fuzzy")
    viewer.get_by_label("Искать", exact=True).fill("demo-confg-1701")
    button(viewer, "Найти").click()
    results = viewer.get_by_role("list", name="Совпадения")
    expect(results.get_by_role("listitem")).to_have_count(4)
    viewer.screenshot(path=EVIDENCE / "golden-search.png", full_page=True)
    return job


def history(api):
    assert {item["sha256"] for item in api.get("files")["items"]} == set(SHA.values())
    return {f: [r["run_id"] for r in api.get(f"files/{sha}/runs")["items"]] for f, sha in SHA.items()}


def check_uploads(api):
    items = query(api, scope="uploads", filters={"min_size": 0})
    assert len(items) == 4
    assert {(i["name"], i["actor_login"], i["channel"], i["status"]) for i in items} == {
        ("A.txt", "one", "web", "new"), ("B.txt", "two", "rest", "new"),
        ("C.txt", "watcher", "watcher", "new"), ("copy.txt", "two", "rest", "duplicate")}
    assert len({i["actor_id"] for i in items}) == 3
    for sha in SHA.values():
        stored = api.get(f"files/{sha}/uploads")["items"]
        assert {(r["batch_id"], r["name"], r["actor_id"], r["created_at"]) for r in stored} == {
            (i["batch_id"], i["name"], i["actor_id"], i["time"]) for i in items if i["sha256"] == sha}
    events = {i["name"]: i for i in items}
    bounds = {"sha256": SHA["A"], "uploaded_from": events["A.txt"]["time"],
              "uploaded_to": events["copy.txt"]["time"]}
    first, = query(api, scope="uploads", filters=bounds)
    assert first["name"] == "A.txt"
    assert not query(api, scope="files", filters={**bounds, "actor_id": events["copy.txt"]["actor_id"]})
    return items


def verify_snapshot(api, record):
    ids, runs = record["ids"], record["runs"]
    assert history(api) == {"A": [runs["A2"], runs["A"]], "B": [runs["B"]], "C": [runs["C2"], runs["C"]]}
    assert check_uploads(api) == record["uploads"]
    assert api.get(ids["graph"])["active_version_id"] == ids["ALL"]
    assert api.get("runtimes/" + ids["runtime"])["manifest"] == record["manifest"]
    for key, run in runs.items():
        trace = record["traces"][key]
        assert api.get(f"runs/{run}") == trace["state"]
        assert api.get(f"runs/{run}/steps")["items"] == trace["steps"]
        assert api.get(f"runs/{run}/results")["items"] == trace["results"]
    actions = query(api, scope="actions", filters={"min_size": 0})
    assert len(actions) == 6 and {a["sha256"] for a in actions} == {SHA["A"], SHA["C"]}
    results = query(api, scope="actions", mode="exact", field="result", query=CONFIG)
    assert len(results) == 3 and {h["module_id"] for h in results} == {ids["extract"]}
    assert not query(api, scope="actions", mode="exact", query="demo-confg-1701")
    scans = query(api, scope="scans", mode="exact", query="DemoAlpha")
    assert {s["sha256"] for s in scans if s.get("job_id") == record["job"]} == {SHA["A"], SHA["C"]}
    assert {s["run_id"] for s in scans if s["scan_kind"] == "node"} == {
        runs[k] for k in ("A", "A2", "C", "C2")}


def test_golden(page, signed_in, admin_api):
    api = admin_api
    assert not api.get("files")["items"]
    tabs = users(page, signed_in)
    editor, viewer = tabs["edit"], tabs["read"]
    ids = library(api, page, editor)
    graph(editor, page, ids)
    token_response = tabs["two"].request.post("/api/v1/keys", data={"label": "golden", "days": 1},
        headers={"Origin": os.environ["AFR_URL"],
                 "X-CSRF-Token": tabs["two"].request.get("/api/v1/auth/session").json()["csrf_token"]})
    assert token_response.status == 201
    token = token_response.json()["token"]
    runs = {"A": upload_web(tabs["one"]),
            "B": upload_rest(tabs["two"], "B.txt", B, token, uuid4().hex)["items"][0]["run_id"],
            "C": upload_inbox(api)}
    traces = {s: verify_run(api, viewer, ids, r, s, "ANY") for s, r in runs.items()}
    job = search(api, ids, viewer)
    expected = {key: [run] for key, run in runs.items()}
    assert history(api) == expected

    editor.bring_to_front()
    # The editor's saved draft still has the same selected start. Follow its single edge.
    button(editor, "К цели").click()
    editor.get_by_label("Совпадение на текущем входе").select_option("ALL")
    ids["ALL"] = publish(editor, page, ids["graph"])
    assert ids["ALL"] != ids["ANY"]
    key = uuid4().hex
    receipt = upload_rest(tabs["two"], "copy.txt", A, token, key)
    assert receipt["items"][0]["status"] == "duplicate"
    assert upload_rest(tabs["two"], "copy.txt", A, token, key) == receipt
    uploads = check_uploads(api)
    assert history(api) == expected
    for sample in ("A", "C"):
        request = api.call("POST", f"files/{SHA[sample]}/reanalyze", key=uuid4().hex, status=202)
        run = runs[sample + "2"] = request["run_id"]
        traces[sample + "2"] = verify_run(api, viewer, ids, run, sample, "ALL")
    viewer.screenshot(path=EVIDENCE / "golden.png", full_page=True)
    record = {"ids": ids, "runs": runs, "job": job, "traces": traces, "uploads": uploads,
              "manifest": api.get("runtimes/" + ids["runtime"])["manifest"]}
    verify_snapshot(api, record)
    (EVIDENCE / "golden.json").write_text(json.dumps(record, indent=2), encoding="utf-8")
