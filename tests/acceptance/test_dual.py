"""Q15–Q17. Build the two-start demo through UI controls in its own empty archive."""

import hashlib
import json
import time
from datetime import datetime
from pathlib import Path
from uuid import uuid4

from playwright.sync_api import expect

from acceptance.samples import EMPTY_ZIP, NESTED, Z, archive
from editor.conftest import admin_api, browser, page, playwright_engine, signed_in
from editor.test_editor import canvas_node, expect_draft_write
from editor.test_yara_history import choose_predecessor, downloaded_source, export_graph
from engine.test_engine import action


EVIDENCE = Path("/evidence")
RULES = {
    "A": 'rule A { condition: uint16(0) == 0x4b50 }',
    "B": 'rule B { condition: filesize >= 22 and uint8(0) == 0x50 }',
    "C": 'rule C { condition: filesize > 0 }',
}
# The expected bytes never come from the server or its path response.
EXPECTED = {"start1": (RULES["C"] + "\n\n" + RULES["A"]).encode(),
            "start2": (RULES["C"] + "\n\n" + RULES["B"]).encode()}
ROUTE = """def run(path, meta, prev):
    assert not prev and meta['original']['sha256'] == meta['sha256']
    return 'original'"""
COUNT = """def run(path, meta, prev):
    import time
    time.sleep(0.4)
    with open(path, 'rb') as f:
        return {'length': len(f.read()), 'previous': len(prev)}"""


def dependencies(api):
    runtime = api.post("runtimes", name="ZIP demo", python="3.13")
    api.wait("trials", runtime["operation_id"])
    api.environment = runtime["id"]
    ids = {k: api.publish_source("rules", k, source) for k, source in RULES.items()}
    ids["route"] = api.publish_source("modules", "Маршрут", ROUTE,
                                       purpose="condition", routes=["original"])
    ids["count"] = api.publish_source("modules", "Размер и контекст", COUNT)
    return ids


def button(scope, name):
    return scope.get_by_role("button", name=name, exact=True)


def publish(page, gid):
    with page.expect_response(f"**/graphs/{gid}/publish") as sent:
        button(page, "Опубликовать").click()
    assert sent.value.ok, sent.value.text()
    version = sent.value.json()["version_id"]
    button(page, "Активировать").click()
    with page.expect_response(f"**/versions/{version}/activate") as active:
        button(page, "Подтвердить активацию").click()
    assert active.value.ok
    expect(button(page, "Активировать")).to_have_count(0)
    return version


def open_node(page, name, kind):
    panel = page.locator(".graph-navigation details").filter(has_text="Узлы схемы")
    if panel.get_attribute("open") is None:
        panel.locator("summary").click()
    button(panel, f"{name} {kind}").click()
    expect(page.get_by_label("Имя узла", exact=True)).to_have_value(name)


def build(page, ids):
    button(page, "Новый граф").click()
    title = page.get_by_label("Название", exact=True)
    title.fill("Два пути ZIP")
    with page.expect_response(lambda r: r.url.endswith("/graphs") and r.request.method == "POST") as pending:
        title.press("Enter")
    assert pending.value.status == 201
    gid = pending.value.json()["id"]
    # One target per port. Every unused output has its own terminal.
    sections = {
        "Вложения": [
            ("start1", "Старт", {"Next": "A"}),
            ("A", "Условие YARA", {"Match": "unpack", "Default": "aMiss", "Error": "aError"}),
            ("unpack", "Действие", {"Next": "jump", "Error": "zipError"}),
            ("jump", "Переход", {"Next": "merge"}),
        ],
        "Оригинал": [
            ("start2", "Старт", {"Next": "B"}),
            ("B", "Условие YARA", {"Match": "route", "Default": "bMiss", "Error": "bError"}),
            ("route", "Условие Python", {"original": "merge", "Match": "routeMatch",
                                        "Default": "routeMiss", "Error": "routeError"}),
        ],
        "Общая": [
            ("merge", "Схождение", {"Next": "C"}),
            ("C", "Условие YARA", {"Match": "count", "Default": "cMiss", "Error": "cError"}),
            ("count", "Действие", {"Next": "finish", "Error": "countError"}),
        ],
    }
    node_ids = {}
    links = set()
    for area, entries in sections.items():
        button(page, "Добавить область").click()
        title.fill(area)
        title.press("Enter")
        expect(page.get_by_label("Название области", exact=True)).to_have_value(area)
        # New nodes use their index in the whole document for the initial grid.
        page.get_by_label("Высота", exact=True).fill(str(750 + len(node_ids) // 2 * 155))
        leaves = [(target, "Завершение", {}) for _, _, targets in entries
                  for target in targets.values() if target.endswith(("Error", "Miss", "Match"))
                  or target == "finish"]
        for name, kind, targets in entries + leaves:
            if name == "start1":
                button(page, "Старт Включён").click()
                page.get_by_role("combobox", name="Область узла").select_option(label=area)
            else:
                button(page.locator(".graph-area-row"), area).click()
                button(page.locator(".graph-palette"), kind).click()
            page.get_by_label("Имя узла", exact=True).fill(name)
            node_ids[name] = page.locator(".graph-inspector-title code").inner_text()
            if name in RULES:
                page.get_by_label("Опубликованное правило").select_option(ids[name])
                button(page.locator(".graph-inspector-content"), "Добавить").click()
            if kind in ("Действие", "Условие Python"):
                module = "zip_recursive" if name == "unpack" else ids[name]
                page.get_by_role("combobox", name="Версия модуля").select_option(module)
            if name.endswith("Error"):
                page.get_by_role("combobox", name="Исход").select_option("failure")
            links.update((name, port, target) for port, target in targets.items())

    for entries in sections.values():
        for name, kind, targets in entries:
            open_node(page, name, kind)
            for port, target in targets.items():
                page.get_by_label("Цель " + port, exact=True).select_option(node_ids[target])
    saved = expect_draft_write(page, gid, 200, button(page, "Сохранить").click)["document"]
    assert {(e["from_id"], e["port"], e["to_id"]) for e in saved["edges"]} == {
        (node_ids[a], port, node_ids[b]) for a, port, b in links
    }
    assert {s["id"] for s in saved["starts"] if s["active"]} == {node_ids["start1"], node_ids["start2"]}
    return gid, node_ids, saved


def check_export(page, dialog, source):
    assert downloaded_source(page, dialog) == source
    button(dialog, "Копировать").click()
    expect(dialog.get_by_text("Исходник скопирован")).to_be_visible()
    assert page.evaluate("navigator.clipboard.readText()").replace("\r\n", "\n").encode() == source
    button(dialog, "Закрыть").click()


def viewport(page):
    # React Flow pans asynchronously. Capture translation and zoom once settled.
    return page.locator(".react-flow__viewport").evaluate("""async view => {
        let stable = 0, last;
        for (let frame = 0; frame < 120; frame++) {
            await new Promise(requestAnimationFrame);
            const current = view.style.transform;
            stable = current === last ? stable + 1 : 0;
            if (stable >= 6) {
                const matrix = new DOMMatrix(current);
                return [matrix.e, matrix.f, matrix.a];
            }
            last = current;
        }
        throw Error("Viewport did not settle");
    }""")


def move_jump_target(page, nodes, document):
    # E04. Change ownership of the target without reconnecting the Jump port.
    area = page.get_by_role("combobox", name="Область узла")
    destination = next(a["id"] for a in document["areas"] if a["name"] == "Оригинал")
    open_node(page, "merge", "Схождение")
    area.select_option(destination)
    open_node(page, "jump", "Переход")
    expect(page.get_by_label("Цель Next", exact=True)).to_have_value(nodes["merge"])
    origin = viewport(page)
    button(page, "К цели").click()
    name = page.get_by_label("Имя узла", exact=True)
    expect(name).to_have_value("merge")
    expect(area).to_have_value(destination)
    assert viewport(page) != origin
    button(page, "Вернуться к виду").click()
    expect(name).to_have_value("jump")
    x, y, zoom = viewport(page)
    assert abs(x - origin[0]) <= 1 and abs(y - origin[1]) <= 1 and abs(zoom - origin[2]) < .001
    return destination


def inspect_editor(page, nodes, document):
    page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    open_node(page, "finish", "Завершение")
    for start, name in (("start1", "jump"), ("start2", "route")):
        edge, = [e["id"] for e in document["edges"]
                 if e["from_id"] == nodes[name] and e["to_id"] == nodes["merge"]]
        check_export(page, choose_predecessor(page, edge), EXPECTED[start])

    for start in ("start1", "start2"):
        button(page, f"{start} Включён").click()
        button(page, "Свернуть ветвь").click()
        if start == "start1":
            expect(canvas_node(page, nodes["finish"])).to_have_count(1)
            expect(canvas_node(page, nodes["start1"])).to_contain_text(
                "Скрыто узлов · 6, правил · 1, условий · 1, действий · 1")
    expect(canvas_node(page, nodes["finish"])).to_have_count(0)
    expect(canvas_node(page, nodes["start1"])).to_contain_text(
        "Скрыто узлов · 13, правил · 2, условий · 2, действий · 2")
    expect(canvas_node(page, nodes["start2"])).to_contain_text(
        "Скрыто узлов · 14, правил · 2, условий · 3, действий · 1")
    button(page, "start1 Включён").click()
    button(page, "Раскрыть ветвь").click()
    expect(canvas_node(page, nodes["finish"])).to_have_count(1)
    expect(canvas_node(page, nodes["A"])).to_have_count(1)
    expect(canvas_node(page, nodes["B"])).to_have_count(0)
    button(page, "Свернуть ветвь").click()
    expect(canvas_node(page, nodes["finish"])).to_have_count(0)
    find = page.get_by_label("Найти в схеме")
    find.fill("finish")
    find.press("Enter")
    page.locator(".graph-search-results button").filter(has_text="finish").click()
    expect(page.get_by_label("Имя узла", exact=True)).to_have_value("finish")
    expect(canvas_node(page, nodes["finish"])).to_have_count(1)
    expect(canvas_node(page, nodes["A"])).to_have_count(1)
    expect(canvas_node(page, nodes["B"])).to_have_count(1)
    size = page.viewport_size
    page.set_viewport_size({"width": 2048, "height": 2500})
    button(page.locator(".graph-stage-heading"), "Вписать схему").click()
    canvas_node(page, nodes["finish"]).wait_for(state="visible")
    viewport(page)
    page.screenshot(path=str(EVIDENCE / "dual.png"), animations="disabled")
    page.set_viewport_size(size)


def overlap(steps):
    # Compare DB timestamps on independent starts only, never HTTP response times.
    windows = [(s["start_id"], datetime.fromisoformat(s["started_at"]),
                datetime.fromisoformat(s["finished_at"])) for s in steps
               if s["kind"] in ("Action", "PythonCondition", "YaraCondition")]
    ms = max((min(b, d) - max(a, c)).total_seconds() * 1000
             for left, a, b in windows for right, c, d in windows if left != right)
    print(f"Q15 independent execution overlap {ms:.3f} ms")
    assert ms > 0
    return ms


def trace(api, run, version, nodes, sample):
    data = api.get(f"runs/{run}/steps?limit=100")
    assert data["version"] == version and not data["next_cursor"]
    rows = data["items"]
    names = {ident: name for name, ident in nodes.items()}
    assert all(r["status"] == "succeeded" for r in rows), rows
    assert {r["node_id"] for r in rows if r["kind"] == "Start"} == {nodes["start1"], nodes["start2"]}
    unpack, = [r for r in rows if r["node_id"] == nodes["unpack"]]
    detail = api.get(f'runs/{run}/steps/{unpack["activation_id"]}')
    root, *children = detail["artifacts"]
    assert root["format"] == "ZIP" and root["sha256"] == hashlib.sha256(sample).hexdigest()
    assert root["artifact_id"] == unpack["artifact_id"]
    parent = root
    if sample == NESTED:
        parent = children[0]
        assert parent["parent_artifact_id"] == root["artifact_id"]
        assert parent["sha256"] == hashlib.sha256(Z).hexdigest() and not parent["emit"]
    if sample == EMPTY_ZIP:
        assert unpack["reason"] == "empty_output" and not children
    else:
        expected = 1 if sample == NESTED else 0
        assert len(children) == 2 + expected
        left, right = children[expected:]
        assert left["artifact_id"] != right["artifact_id"]
        assert left["sha256"] == right["sha256"] == hashlib.sha256(b"abc").hexdigest()
        assert [left["ordinal"], right["ordinal"]] == [expected, expected + 1]
        assert [left["label"], right["label"]] == ["left/a.txt", "right/a.txt"]
        assert all(c["emit"] and c["parent_artifact_id"] == parent["artifact_id"] for c in (left, right))

    expected_counts = {root["artifact_id"]: {"length": len(sample), "previous": 0}}
    expected_counts.update({c["artifact_id"]: {"length": 3, "previous": 1}
                            for c in children if c["emit"]})
    results = api.get(f"runs/{run}/results")["items"]
    assert len(results) == len(expected_counts) + 1
    assert {r["artifact_id"]: r["value"] for r in results if r["node_id"] == nodes["count"]} == expected_counts
    assert [r["value"] for r in results if r["node_id"] == nodes["unpack"]] == [{"entries": len(children)}]
    hits = api.post("search/query", scope="actions", filters={"run_id": run})["items"]
    assert {(h["activation_id"], h["artifact_id"]) for h in hits} == {
        (r["activation_id"], r["artifact_id"]) for r in results
    }
    by_id = {r["activation_id"]: r for r in rows}
    ends = [r for r in rows if r["kind"] == "End"]
    assert len(ends) == len(expected_counts)
    assert {r["artifact_id"] for r in ends} == set(expected_counts)
    for end in ends:
        path = []
        current = end
        while current:
            path.append(names[current["node_id"]])
            assert len(path) <= len(rows)
            current = by_id[current["parent_activation_id"]] if current["parent_activation_id"] else None
        branch = (["start2", "B", "route"] if end["artifact_id"] == root["artifact_id"]
                  else ["start1", "A", "unpack", "jump"])
        assert path[::-1] == branch + ["merge", "C", "count", "finish"]
    return {"steps": rows, "results": results, "artifacts": detail["artifacts"]}


def snapshot(api, sha):
    job = api.post("search/yara", source=RULES["C"])["job_id"]
    stop = time.monotonic() + 120
    while (state := api.get(f"search/yara/{job}"))["remaining"]:
        assert time.monotonic() < stop, state
        time.sleep(.25)
    assert state["total"] == state["matched"] == 1
    only, = api.get(f"search/yara/{job}/results")["items"]
    assert only["sha256"] == sha and only["rules"] == ["C"]
    return job


def comparable(trace):
    # The same document's node and module IDs must survive changing area coordinates.
    steps = sorted((s["start_id"], s["node_id"], s["port"], s["sha256"]) for s in trace["steps"])
    values = sorted((r["module_id"], json.dumps(r["value"], sort_keys=True)) for r in trace["results"])
    return steps, values


def test_q15_q16_q17_two_starts(page, admin_api):
    api = admin_api
    assert not api.get("files")["items"]
    ids = dependencies(api)
    gid, nodes, draft = build(page, ids)
    version = publish(page, gid)
    inspect_editor(page, nodes, draft)

    run = api.start(Z)
    sha = hashlib.sha256(Z).hexdigest()
    assert len(api.get("files")["items"]) == len(api.get(f"files/{sha}/runs")["items"]) == 1
    first = trace(api, run, version, nodes, Z)
    evidence = dict(document=draft, version=version, trace=first, overlap_ms=overlap(first["steps"]),
                    archive_job=snapshot(api, sha))
    (EVIDENCE / "dual.json").write_text(json.dumps(evidence, ensure_ascii=False, indent=2), encoding="utf-8")

    page.goto(f"/#/graphs/{gid}")
    expect(page.get_by_label("Ревизия графа")).to_have_value("draft")
    destination = move_jump_target(page, nodes, draft)
    button(page.locator(".graph-area-row"), "Вложения").click()
    x = page.get_by_label("X", exact=True)
    before = int(x.input_value())
    x.fill(str(before + 20))
    moved = expect_draft_write(page, gid, 200, button(page, "Сохранить").click)["document"]
    assert moved["edges"] == draft["edges"]
    assert next(n["area_id"] for n in moved["nodes"] if n["id"] == nodes["merge"]) == destination
    for key in ("nodes", "starts"):
        assert [n for n in moved[key] if n["id"] != nodes["merge"]] == [
            n for n in draft[key] if n["id"] != nodes["merge"]]
    assert next(a["x"] for a in moved["areas"] if a["name"] == "Вложения") == before + 20
    updated = publish(page, gid)
    assert updated != version
    replay = api.call("POST", f"files/{sha}/reanalyze", key=uuid4().hex)["run_id"]
    assert api.wait("runs", replay)["version"] == updated
    assert comparable(trace(api, replay, updated, nodes, Z)) == comparable(first)

    for leaf in [s for s in first["steps"] if s["kind"] == "End"]:
        path = "start1" if leaf["start_id"] == nodes["start1"] else "start2"
        page.goto(f'/#/files/{sha}?run={run}&step={leaf["activation_id"]}')
        detail = page.locator(".step-detail")
        expect(detail).to_contain_text(leaf["artifact_id"])
        expect(detail.get_by_role("link", name="Открыть шаг на схеме")).to_have_attribute(
            "href", f'#/graphs/{gid}/versions/{version}?run={run}&step={leaf["activation_id"]}')
        button(detail, "Собрать YARA до корня").click()
        dialog = page.get_by_role("dialog", name="Собрать YARA до корня")
        button(dialog, "Собрать исходники").click()
        check_export(page, dialog, EXPECTED[path])

    for sample in (NESTED, EMPTY_ZIP):
        trace(api, api.start(sample), updated, nodes, sample)

    # A separate publication has two different routes from the same start,
    # an ordered pair of rules in one node, repeated names and a rule-free start.
    other = export_graph(ids)
    next(n for n in other["nodes"] if n["id"] == "b")["rule_ids"] = [ids["B"], ids["C"]]
    graph, revision = api.publish(other)
    ref = dict(graph_id=graph, version_id=revision, node_id="leaf", instance_path=[])
    for edge, sequence, warning in (("c-Match", "CBCA", "duplicate_name:C"),
                                    ("repeat-Match", "AA", "duplicate_name:A"),
                                    ("right-Next", "", "no_rules")):
        path = api.post("yara/paths", **ref, path=[{"edge_id": edge, "instance_path": []}])
        assert path["complete"]
        result = api.post("yara/assemble", **ref, path=path["path"])
        assert result["text"].encode() == b"\n\n".join(RULES[r].encode() for r in sequence)
        assert [v["id"] for v in result["versions"]] == [ids[r] for r in sequence]
        assert result["warnings"] == [warning]

    # Separate inputs after the one-original snapshot. A malformed second
    # entry must never release the first one to a downstream step.
    api.active = updated
    invalid_module = api.publish_source("modules", "Invalid manifest", """def run(path, meta, prev):
    from afr_sdk import ArtifactBatch
    from io import BytesIO
    batch = ArtifactBatch({'count': 2})
    batch.add(BytesIO(b'abc'), 'first.txt')
    batch.add(BytesIO(b'abc'), 'second.txt')
    batch.items[1]['ordinal'] = 0
    return batch""")
    oversized = archive([(f"file-{i}.txt", b"abc") for i in range(101)])
    for module, data, code in ((invalid_module, b"bad manifest", "invalid_result"),
                               ("zip", oversized, "budget_limit")):
        api.activate(*api.publish(action(module)))
        rejected = api.start(data, "failed")
        steps = api.get(f"runs/{rejected}/steps")["items"]
        step, = [s for s in steps if s["kind"] == "Action"]
        assert step["error_code"] == code
        assert {s["artifact_id"] for s in steps} == {step["artifact_id"]}
        assert not api.get(f"runs/{rejected}/results")["items"]
        detail = api.get(f'runs/{rejected}/steps/{step["activation_id"]}')
        assert len(detail["artifacts"]) == 1
        assert detail["artifacts"][0]["depth"] == 0
