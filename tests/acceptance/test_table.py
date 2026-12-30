"""Q06–Q07. Real graph drafts, group instances, ordered rules and previews."""
import json
from pathlib import Path
from time import perf_counter

from playwright.sync_api import expect

from acceptance.samples import A, C, ALPHA, BETA
from editor.conftest import admin_api, browser, page, playwright_engine, signed_in


def edge(src, dst, port="Next"):
    return {"id": src + "-" + port, "from_id": src, "to_id": dst, "port": port}


def node(ident, kind, x, y, **settings):
    return {"id": ident, "name": ident, "kind": kind, "x": x, "y": y, **settings}


def button(scope, title):
    return scope.get_by_role("button", name=title, exact=True)


def save(page, path):
    with page.expect_response(lambda r: r.request.method == "PUT" and
                              r.url.endswith("/" + path + "/draft")) as request:
        button(page, "Сохранить").click()
    assert request.value.status == 200
    expect(button(page, "Сохранить")).to_be_disabled()
    return request.value.json()


def insert_rule(page, path, parent, title, rule, match, error):
    page.goto("/#/" + path)
    page.locator(f'.react-flow__node[data-id="{parent}"]').click()
    button(page, "Добавить условие").click()
    dialog = page.get_by_role("dialog", name="Упорядоченные условия")
    button(dialog, "Добавить строку").click()
    button(dialog, "Условие YARA").click()
    page.get_by_label("Имя узла", exact=True).fill(title)
    page.get_by_label("Опубликованное правило").select_option(rule)
    button(page.locator(".graph-inspector-content"), "Добавить").click()
    page.get_by_label("Цель Match").select_option(match)
    page.get_by_label("Цель Error").select_option(error)
    result = save(page, path)
    table, = result["document"]["ordered_sets"]
    condition, = table["conditions"]
    assert table["from_id"] == parent
    assert next(n for n in result["document"]["nodes"] if n["id"] == condition)["rule_ids"] == [rule]
    return condition


def group_flow(page, api, alpha, beta, sample):
    group = {"schema_version": "Graph/v1", "starts": [], "entry_id": "entry",
             "outputs": ["yes", "no", "failed"],
             "nodes": [node("entry", "Jump", 0, 0)] + [
                 node(k, "Return", 520, j * 150, port=k) for j, k in enumerate(("yes", "no", "failed"))],
             "edges": [edge("entry", "no")]}
    gid = api.draft(group, "groups")
    inner = insert_rule(page, "groups/" + gid, "entry", "Nested Alpha", alpha, "yes", "failed")
    version = api.post(f"groups/{gid}/publish", revision=2)["version_id"]
    graph = {"schema_version": "Graph/v1", "starts": [{"id": "root", "active": True}],
             "nodes": [node("root", "Start", 0, 0), node("call", "Group", 500, 0, group_id=version),
                       node("match", "End", 750, 0, outcome="success"),
                       node("miss", "End", 750, 170, outcome="success"),
                       node("failure", "End", 750, 340, outcome="failure")],
             "edges": [edge("root", "miss"), edge("call", "match", "yes"),
                       edge("call", "miss", "no"), edge("call", "failure", "failed")]}
    graph_id = api.draft(graph)
    outer = insert_rule(page, "graphs/" + graph_id, "root", "Outer Beta", beta, "call", "failure")

    def verify():
        steps = api.preview(graph_id, sample, revision=2)["items"]
        assert [s["node_id"] for s in steps] == ["root", outer, "call", "entry", inner, "yes", "match"]
        assert steps[4]["instance_path"] == ["call"]

    verify()
    button(page, "root Включён").click()
    button(page, "Свернуть ветвь").click()
    root = page.locator('.react-flow__node[data-id="root"]')
    expect(root).to_contain_text("Скрыто узлов · 10, правил · 2, условий · 2, действий · 0")
    page.reload()
    expect(root).to_contain_text("правил · 2")
    page.get_by_label("Найти в схеме").fill("DemoAlpha")
    button(page, "Найти").click()
    page.locator(".graph-search-results button").filter(has_text="Nested Alpha").click()
    expect(page.get_by_label("Имя узла", exact=True)).to_have_value("Nested Alpha")
    expect(page.locator(".graph-instance")).to_contain_text("call")
    button(page, "Вернуться к виду").click()
    expect(root).to_contain_text("правил · 2")
    button(page, "Раскрыть ветвь").click()
    page.reload()
    expect(page.locator('.react-flow__node[data-id="call"]')).to_be_visible()
    verify()


def large_table(alpha, beta):
    order = [f"row-{i:04d}" for i in range(1, 1001)]
    nodes = [node("main", "Start", 0, 0)] + [
        node(name, "End", 960, i * 170, outcome="failure" if name == "bad" else "success")
        for i, name in enumerate(("yesA", "yesB", "skip", "bad"))]
    edges = [edge("main", order[0])]
    for i, ident in enumerate(order):
        nodes.append(node(ident, "YaraCondition", 260, i * 180, policy="ANY",
                          rule_ids=[beta if i == 1 else alpha]))
        edges.extend([edge(ident, "yesB" if i == 1 else "yesA", "Match"),
                      edge(ident, "bad", "Error"),
                      edge(ident, order[i+1] if i+1 < len(order) else "skip", "Default")])
    return {"schema_version": "Graph/v1", "nodes": nodes, "edges": edges,
            "starts": [{"id": "main", "active": True}],
            "ordered_sets": [{"id": "priority", "from_id": "main", "port": "Next",
                              "conditions": order, "fallback_id": "skip"}]}


def verify_order(doc, order):
    table, = doc["ordered_sets"]
    assert table["conditions"] == order
    targets = {(e["from_id"], e["port"]): e["to_id"] for e in doc["edges"]}
    assert len(targets) == len(doc["edges"]) == 3001
    assert targets["main", "Next"] == order[0]
    for i, row in enumerate(order):
        assert targets[row, "Default"] == (order[i+1] if i+1 < len(order) else "skip")
        assert targets[row, "Match"] == ("yesB" if row == "row-0002" else "yesA")
        assert targets[row, "Error"] == "bad"


def test_table(page, admin_api):
    api = admin_api
    alpha = api.publish_source("rules", "Alpha", ALPHA)
    beta = api.publish_source("rules", "Beta", BETA)
    both = api.upload(C)["sha256"]
    first = api.upload(A)["sha256"]
    group_flow(page, api, alpha, beta, both)
    doc = large_table(alpha, beta)
    gid = api.draft(doc)

    def path(sample, revision):
        return [s["node_id"] for s in api.preview(gid, sample, revision)["items"]]

    assert path(both, 1) == ["main", "row-0001", "yesA"]
    page.set_default_timeout(60000)
    page.goto("/#/graphs/" + gid)
    button(page, "main Включён").click()
    dialog = page.get_by_role("dialog", name="Упорядоченные условия")
    table = dialog.get_by_role("table")
    t0 = perf_counter()
    button(page, "Таблица условий").click()
    expect(table).to_have_attribute("aria-rowcount", "1001", timeout=60000)
    opened = perf_counter()
    search = dialog.get_by_label("Фильтр строк")
    search.fill("row-0999")
    expect(table).to_have_attribute("aria-rowcount", "2")
    expect(button(table, "row-0999")).to_be_visible()
    found = perf_counter()
    expect(button(table, "Поднять строку 999")).to_be_disabled()
    search.clear()
    button(table, "Поднять строку 2").click()
    expect(table.locator('[aria-rowindex="2"]')).to_contain_text("row-0002")
    page.screenshot(path="/evidence/table.png")
    button(dialog, "Закрыть").click()
    expect(dialog).to_have_count(0)
    saving = perf_counter()
    saved = save(page, "graphs/" + gid)
    finished = perf_counter()
    order = doc["ordered_sets"][0]["conditions"]
    order[:2] = order[1::-1]
    verify_order(saved["document"], order)
    verify_order(api.get(f"graphs/{gid}/draft")["document"], order)
    assert path(both, 2) == ["main", "row-0002", "yesB"]
    assert path(first, 2) == ["main", "row-0002", "row-0001", "yesA"]
    metrics = {"rows": len(order), "graph": gid, "open_ms": round(1000 * (opened-t0)),
               "filter_ms": round(1000 * (found-opened)), "save_ms": round(1000 * (finished-saving))}
    print("Q07", metrics)
    Path("/evidence/table.json").write_text(json.dumps(metrics), encoding="utf-8")
