"""Verify exact YARA downloads and artifact-specific history against the stack."""

from uuid import uuid4

from playwright.sync_api import expect

from fixtures.versions import RULES, bind


def export_graph(ids):
    nodes = []
    edges = []

    def node(ident, kind, x, y, **settings):
        nodes.append({
            "id": ident, "kind": kind, "name": ident, "x": x, "y": y, **settings,
        })

    def edge(source, target, port="Next"):
        edges.append({
            "id": f"{source}-{port}", "from_id": source, "to_id": target, "port": port,
        })

    node("left", "Start", 0, 0)
    node("right", "Start", 0, 520)
    node("a", "YaraCondition", 230, 0, rule_ids=[ids["A"]], policy="ANY")
    node("b", "YaraCondition", 460, 0, rule_ids=[ids["B"]], policy="ANY")
    node("repeat", "YaraCondition", 460, 190, rule_ids=[ids["A"]], policy="ANY")
    node("c", "YaraCondition", 690, 0, rule_ids=[ids["C"]], policy="ANY")
    node("leaf", "End", 930, 200, outcome="success")
    node("skipped", "End", 930, 400, outcome="success")
    node("failed", "End", 930, 580, outcome="failure")

    edge("left", "a")
    edge("right", "leaf")
    edge("a", "b", "Match")
    edge("a", "repeat", "Default")
    edge("b", "c", "Match")
    edge("repeat", "leaf", "Match")
    edge("c", "leaf", "Match")
    for source in ("b", "repeat", "c"):
        edge(source, "skipped", "Default")
    for source in ("a", "b", "repeat", "c"):
        edge(source, "failed", "Error")

    return {
        "schema_version": "Graph/v1",
        "starts": [{"id": name, "active": True} for name in ("left", "right")],
        "nodes": nodes,
        "edges": edges,
        "ordered_sets": [],
        "areas": [],
    }


def choose_predecessor(page, edge):
    page.get_by_role("button", name="Собрать YARA до корня", exact=True).click()
    dialog = page.get_by_role("dialog", name="Собрать YARA до корня")
    expect(dialog.get_by_text("Выберите предыдущее ребро")).to_be_visible()
    dialog.get_by_role("button").filter(has_text="Ребро " + edge).click()
    dialog.get_by_role("button", name="Собрать исходники").click()
    return dialog


def downloaded_source(page, dialog):
    with page.expect_download() as downloading:
        dialog.get_by_role("button", name="Скачать .yar").click()
    download = downloading.value
    assert download.suggested_filename.endswith(".yar")
    return download.path().read_bytes()


def test_e11_e12_e13_choose_and_download_exact_yara(api, page):
    graph, version = api.publish(export_graph(api.ids))
    page.goto(f"/#/graphs/{graph}/versions/{version}")
    page.locator('.react-flow__node[data-id="leaf"]').click()

    dialog = choose_predecessor(page, "c-Match")
    assert downloaded_source(page, dialog) == "\n\n".join(RULES[r] for r in "CBA").encode()
    expect(dialog.get_by_text("старт «left»", exact=False)).to_be_visible()
    dialog.get_by_role("button", name="Закрыть").click()

    dialog = choose_predecessor(page, "repeat-Match")
    assert downloaded_source(page, dialog) == "\n\n".join([RULES["A"]] * 2).encode()
    expect(dialog.get_by_text("Повторяется имя правила «A».")).to_be_visible()
    dialog.get_by_role("button", name="Закрыть").click()

    dialog = choose_predecessor(page, "right-Next")
    expect(dialog.get_by_text("На выбранном пути нет условий YARA.")).to_be_visible()
    expect(dialog.get_by_role("button", name="Скачать .yar")).to_have_count(0)


def test_e18_open_historical_artifacts_with_equal_hashes(api, page):
    graph, version = api.publish(bind("fork", api.ids))
    api.activate(graph, version)
    run = api.start(("editor-e18-" + uuid4().hex).encode())
    sha = api.get(f"runs/{run}")["sha256"]
    steps = api.get(f"runs/{run}/steps?limit=100")["items"]
    endpoints = [
        step for step in steps if step["node_id"] == "done" and step["start_id"] == "one"
    ]
    assert len(endpoints) == 2
    assert len({step["sha256"] for step in endpoints}) == 1
    assert len({step["artifact_id"] for step in endpoints}) == 2
    new_graph, new_version = api.publish(export_graph(api.ids))
    api.activate(new_graph, new_version)

    for step in endpoints:
        activation = step["activation_id"]
        page.goto(f"/#/files/{sha}?run={run}&step={activation}")
        details = page.locator(".step-detail")
        artifact = details.locator(".step-file")
        expect(artifact).to_have_count(1)
        expect(artifact).to_contain_text(step["artifact_id"])
        expect(artifact).to_contain_text(step["sha256"])
        expect(details.get_by_role("link", name="Открыть шаг на схеме")).to_have_attribute(
            "href", f"#/graphs/{graph}/versions/{version}?run={run}&step={activation}"
        )
        expect(details.get_by_text("Родитель ·", exact=False)).to_be_visible()
        expect(details.get_by_text("Глубина распаковки · 1", exact=False)).to_be_visible()
        for node in ("read", "join", "split", "one"):
            details.get_by_role("button", name="Открыть шаг", exact=False).click()
            expect(details.locator(".pairs dd").first).to_contain_text(node)
        expect(details.get_by_role("button", name="Открыть шаг", exact=False)).to_have_count(0)
        expect(details.get_by_role("button", name="Вернуться к дочернему шагу")).to_be_visible()
