"""Use the graph UI with Chromium, PostgreSQL and the real V2-03 HTTP API."""

import os
from uuid import uuid4

import pytest
from playwright.sync_api import expect


def graph_document(label="Начало"):
    return {
        "schema_version": "Graph/v1",
        "starts": [{"id": "start", "active": True}],
        "nodes": [
            {"id": "start", "kind": "Start", "name": label, "x": 0, "y": 0},
            {"id": "end", "kind": "End", "name": "Итог", "outcome": "success", "x": 320, "y": 0},
        ],
        "edges": [{"id": "next", "from_id": "start", "port": "Next", "to_id": "end"}],
    }


def canvas_node(page, ident):
    return page.locator(f'.react-flow__node[data-id="{ident}"]')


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


def canvas_title(page, label):
    canvas = page.get_by_label("Полотно графа", exact=True)
    return canvas.locator(".react-flow__node").filter(has=page.get_by_text(label, exact=True))


def expect_editor(page):
    expect(page.get_by_role("heading", name="Конвейер", exact=True)).to_be_visible(timeout=15000)


def expect_draft_write(page, ident, status, click):
    with page.expect_response(
        lambda reply: reply.url.endswith(f"/graphs/{ident}/draft")
        and reply.request.method == "PUT"
    ) as pending:
        click()
    assert pending.value.status == status, pending.value.text()
    return pending.value.json()


def test_e01_build_two_starts_and_reopen(page, admin_api):
    name = f"Два старта {uuid4().hex[:8]}"
    page.get_by_role("button", name="Новый граф", exact=True).click()
    title = page.get_by_label("Название", exact=True)
    title.fill(name)
    with page.expect_response(
        lambda reply: reply.url.endswith("/api/v1/graphs") and reply.request.method == "POST"
    ) as created:
        title.press("Enter")
    assert created.value.status == 201
    initial = created.value.json()
    graph_id = initial["id"]
    start_button = page.get_by_role("button", name="Старт", exact=True)
    end_button = page.get_by_role("button", name="Завершение", exact=True)
    expect(start_button).to_be_visible()
    inspector = page.get_by_label("Имя узла", exact=True)
    existing = initial["document"]["nodes"]
    start = next((node for node in existing if node["kind"] == "Start"), None)
    end = next((node for node in existing if node["kind"] == "End"), None)

    if end:
        canvas_node(page, end["id"]).click()
    else:
        end_button.press("Enter")
    inspector.fill("Общий результат")
    if start:
        canvas_node(page, start["id"]).click()
    else:
        start_button.press("Enter")
    inspector.fill("Начало альфа")
    page.get_by_label("Цель Next", exact=True).select_option(label="Общий результат · без области")
    start_button.press("Enter")
    inspector.fill("Начало бета")
    page.get_by_label("Цель Next", exact=True).select_option(label="Общий результат · без области")

    saved = expect_draft_write(
        page, graph_id, 200, page.get_by_role("button", name="Сохранить", exact=True).click
    )
    document = saved["document"]
    assert len(document["starts"]) == 2 and all(start["active"] for start in document["starts"])
    by_name = {node["name"]: node["id"] for node in document["nodes"]}
    assert {(link["from_id"], link["port"], link["to_id"]) for link in document["edges"]} == {
        (by_name["Начало альфа"], "Next", by_name["Общий результат"]),
        (by_name["Начало бета"], "Next", by_name["Общий результат"]),
    }
    page.reload()
    expect_editor(page)
    for label in by_name:
        expect(canvas_title(page, label)).to_be_visible()
    assert admin_api.get(f"graphs/{graph_id}/draft") == saved
    page.set_viewport_size({"width": 390, "height": 844})
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")
    page.get_by_role("link", name="Архив", exact=True).click()
    expect(page.get_by_role("heading", name="Архив файлов")).to_be_visible()


def test_e14_validation_points_to_the_failing_node(page, admin_api):
    document = graph_document()
    document["nodes"].extend(
        [
            {"id": "jump", "name": "Переход с циклом", "kind": "Jump", "x": 240, "y": 160},
            {
                "id": "check",
                "name": "Неопубликованное правило",
                "kind": "YaraCondition",
                "policy": "ALL",
                "rule_ids": [str(uuid4())],
                "x": 620,
                "y": 120,
            },
        ]
    )
    document["edges"] = [
        {"id": "first", "from_id": "start", "port": "Next", "to_id": "jump"},
        {"id": "cycle", "from_id": "jump", "port": "Next", "to_id": "jump"},
    ]
    ident = admin_api.draft(document)
    page.goto(f"/#/graphs/{ident}")
    check = page.get_by_role("button", name="Проверить", exact=True)
    with page.expect_response(f"**/graphs/{ident}/validate") as request:
        check.click()
    assert request.value.status == 200
    assert {"cycle", "invalid_rule", "unconnected"} <= {
        issue["code"] for issue in request.value.json()["issues"]
    }
    page.get_by_role("button", name="Переход образует цикл.", exact=False).click()
    expect(page.get_by_label("Имя узла", exact=True)).to_have_value("Переход с циклом")


def test_e15_stale_tab_keeps_its_local_edits(page, admin_api):
    ident = admin_api.draft(graph_document())
    browser_path = f"/#/graphs/{ident}"
    page.goto(browser_path)
    duplicate = page.context.new_page()
    duplicate.goto(browser_path)

    for tab, value in [(page, "Серверная правка"), (duplicate, "Локальная правка")]:
        # Use the keyboard-accessible start list even when Chromium defers canvas measurement.
        tab.bring_to_front()
        tab.get_by_role("button", name="Начало Включён").click()
        tab.get_by_label("Имя узла", exact=True).fill(value)

    page.bring_to_front()
    saved = expect_draft_write(
        page, ident, 200, page.get_by_role("button", name="Сохранить", exact=True).click
    )
    duplicate.bring_to_front()
    conflict = expect_draft_write(
        duplicate, ident, 409, duplicate.get_by_role("button", name="Сохранить", exact=True).click
    )
    assert conflict["details"]["revision"] == saved["revision"]
    expect(duplicate.get_by_label("Имя узла", exact=True)).to_have_value("Локальная правка")
    dialog = duplicate.get_by_role("dialog", name="Конфликт сохранения", exact=True)
    expect(dialog).to_be_visible()
    dialog.get_by_label("Имя копии").fill(f"Копия {uuid4().hex}")
    with duplicate.expect_response(
        lambda reply: reply.url.endswith("/api/v1/graphs") and reply.request.method == "POST"
    ) as copied:
        dialog.get_by_role("button", name="Сохранить мои правки в копию", exact=True).click()
    assert copied.value.status == 201
    copy = copied.value.json()
    assert copy["id"] != ident
    assert copy["document"]["nodes"][0]["name"] == "Локальная правка"
    assert admin_api.get(f"graphs/{ident}/draft")["document"]["nodes"][0]["name"] == "Серверная правка"
    duplicate.close()


def test_e15_retry_after_lost_save_response_reuses_key(page, admin_api):
    ident = admin_api.draft(graph_document())
    page.goto(f"/#/graphs/{ident}")
    canvas_title(page, "Начало").click()
    page.get_by_label("Имя узла", exact=True).fill("Сохранение после обрыва")
    keys = []

    def interrupt_first_save(route):
        if route.request.method != "PUT":
            route.continue_()
            return
        keys.append(route.request.headers["idempotency-key"])
        if len(keys) == 1:
            assert route.fetch().status == 200
            route.abort()
        else:
            route.continue_()

    page.route(f"**/graphs/{ident}/draft", interrupt_first_save)
    save = page.get_by_role("button", name="Сохранить", exact=True)
    with page.expect_event("requestfailed", predicate=lambda req: req.method == "PUT"):
        save.click()
    expect(save).to_be_enabled()
    saved = expect_draft_write(page, ident, 200, save.click)
    assert len(keys) == 2 and keys[0] == keys[1]
    assert saved["revision"] == 2
    assert admin_api.get(f"graphs/{ident}/draft") == saved


@pytest.mark.parametrize("role", ["viewer", "analyst", "editor"])
def test_e16_roles_agree_with_api(role, admin_api, signed_in):
    name = f"Роли {uuid4().hex[:8]}"
    document = graph_document(name)
    ident, version = admin_api.publish(document)
    password = uuid4().hex
    login = f"editor-test-{uuid4().hex[:10]}"
    admin_api.post("users", login=login, role=role, password=password)
    path = f"/#/graphs/{ident}" if role == "editor" else f"/#/graphs/{ident}/versions/{version}"
    page = signed_in(login, password, path)
    expect_editor(page)
    canvas_title(page, name).click()
    editor_control = page.get_by_role("button", name="Сохранить", exact=True)
    input_control = page.get_by_label("Имя узла", exact=True)
    if role == "editor":
        expect(editor_control).to_be_visible()
        expect(input_control).to_be_enabled()
    else:
        expect(editor_control).to_have_count(0)
        expect(input_control).to_be_disabled()
    expect(page.get_by_role("button", name="Опубликовать", exact=True)).to_have_count(0)

    session = page.request.get("/api/v1/auth/session").json()
    headers = {"Origin": os.environ["AFR_URL"], "X-CSRF-Token": session["csrf_token"]}
    api_path = f"/api/v1/graphs/{ident}"
    assert page.request.get(f"{api_path}/versions/{version}").ok
    result = page.request.get(f"{api_path}/draft")
    assert result.status == (200 if role == "editor" else 403)
    denied = page.request.post(f"{api_path}/publish", headers=headers, data={"revision": 1})
    assert denied.status == 403


def test_keyboard_move_survives_undo_save_and_reload(page, admin_api):
    graph = admin_api.draft(graph_document())
    page.goto(f"/#/graphs/{graph}")
    node = canvas_node(page, "start")
    save = page.get_by_role("button", name="Сохранить", exact=True)
    expect(node).to_be_visible()
    expect(page.locator(".react-flow__edge")).to_have_count(1)
    expect(save).to_be_disabled()
    node.click()
    before = node.evaluate("element => element.style.transform")
    node.press("ArrowRight")
    expect(save).to_be_enabled()
    after = node.evaluate("element => element.style.transform")
    assert before != after
    page.get_by_role("button", name="Отменить правку", exact=True).click()
    expect(save).to_be_disabled()
    assert node.evaluate("element => element.style.transform") == before
    page.get_by_role("button", name="Повторить правку", exact=True).click()
    saved = expect_draft_write(page, graph, 200, save.click)
    start = next(item for item in saved["document"]["nodes"] if item["id"] == "start")
    assert start["x"] > 0 and start["y"] == 0
    expect(save).to_be_disabled()
    page.reload()
    expect(node).to_be_visible()
    assert node.evaluate("element => element.style.transform") == after
    assert admin_api.get(f"graphs/{graph}/draft") == saved


def test_edits_during_validation_do_not_publish_an_older_revision(page, admin_api):
    graph = admin_api.draft(graph_document())
    page.goto(f"/#/graphs/{graph}")
    page.get_by_role("button", name="Начало Включён").click()
    pending = []
    url = f"**/graphs/{graph}/validate"
    page.route(url, lambda route: pending.append(route), times=1)
    with page.expect_request(url):
        page.get_by_role("button", name="Опубликовать", exact=True).click()
    name = page.get_by_label("Имя узла", exact=True)
    name.fill("Правка после запроса")
    route, = pending
    response = route.fetch()
    assert response.ok and response.json()["valid"]
    route.fulfill(response=response)
    expect(page.locator(".graph-message")).to_contain_text("Черновик изменился")
    expect(name).to_have_value("Правка после запроса")
    assert not admin_api.get(f"graphs/{graph}/versions")["items"]
    saved = expect_draft_write(
        page, graph, 200, page.get_by_role("button", name="Сохранить", exact=True).click
    )
    assert saved["document"]["nodes"][0]["name"] == "Правка после запроса"


def test_new_group_version_preserves_edits_made_while_loading(page, admin_api):
    group = {
        "schema_version": "Graph/v1",
        "starts": [],
        "entry_id": "j",
        "outputs": ["done"],
        "nodes": [
            {"id": "j", "kind": "Jump", "name": "Переход"},
            {"id": "out", "kind": "Return", "port": "done"},
        ],
        "edges": [{"id": "inside", "from_id": "j", "port": "Next", "to_id": "out"}],
    }
    group_id, first = admin_api.publish(group, "groups")
    group["nodes"][0]["name"] = "Обновлённый переход"
    admin_api.call("PUT", f"groups/{group_id}/draft", {"revision": 1, "document": group})
    second = admin_api.post(f"groups/{group_id}/publish", revision=2)["version_id"]
    group["outputs"] = ["exit"]
    group["nodes"][1]["port"] = "exit"
    admin_api.call("PUT", f"groups/{group_id}/draft", {"revision": 2, "document": group})
    third = admin_api.post(f"groups/{group_id}/publish", revision=3)["version_id"]
    doc = graph_document()
    doc["nodes"][1]["x"] = 520
    doc["nodes"].append({
        "id": "call", "kind": "Group", "group_id": first, "name": "Вызов", "x": 260, "y": 0,
    })
    doc["edges"][0]["to_id"] = "call"
    doc["edges"].append({"id": "tail", "from_id": "call", "port": "done", "to_id": "end"})
    graph = admin_api.draft(doc)
    page.goto(f"/#/graphs/{graph}")
    canvas_node(page, "call").click()
    select = page.get_by_role("combobox", name="Версия группы")
    expect(page.get_by_label("Цель done", exact=True)).to_have_value("end")
    name = page.get_by_label("Имя узла", exact=True)
    # Hold the response to the actual request until a later local edit has been made.
    pending = []
    url = f"**/groups/{group_id}/versions/{second}"
    page.route(url, lambda route: pending.append(route), times=1)
    with page.expect_request(url):
        select.select_option(second)
    expect(select).to_be_disabled()
    name.fill("Новое имя")
    route, = pending
    response = route.fetch()
    assert response.ok
    route.fulfill(response=response)
    expect(select).to_have_value(second)
    expect(select).to_be_enabled()
    expect(name).to_have_value("Новое имя")
    saved = expect_draft_write(
        page, graph, 200, page.get_by_role("button", name="Сохранить", exact=True).click
    )
    call = next(item for item in saved["document"]["nodes"] if item["id"] == "call")
    assert (call["name"], call["group_id"]) == ("Новое имя", second)
    assert saved["document"]["edges"] == doc["edges"]
    assert admin_api.get(f"graphs/{graph}/draft") == saved

    # A renamed port can occupy exactly the same space as the previous one.
    edges = page.locator(".react-flow__edge")
    expect(edges).to_have_count(2)
    page.once("dialog", lambda dialog: dialog.accept())
    select.select_option(third)
    page.get_by_role("button", name="Удалить связь", exact=True).click()
    expect(edges).to_have_count(1)
    page.get_by_label("Цель exit", exact=True).select_option("end")
    expect(edges).to_have_count(2)
    updated = expect_draft_write(
        page, graph, 200, page.get_by_role("button", name="Сохранить", exact=True).click
    )
    outgoing = [edge for edge in updated["document"]["edges"] if edge["from_id"] == "call"]
    assert [(edge["port"], edge["to_id"]) for edge in outgoing] == [("exit", "end")]
