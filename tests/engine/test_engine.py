"""V2-03 acceptance with a real Docker runner, PostgreSQL, HTTP and Chromium."""
import hashlib
import io
import json
import os
import time
import zipfile
from collections import Counter
from pathlib import Path
from uuid import uuid4

from playwright.sync_api import expect

from fixtures.versions import ROOT, RULES, bind


EXPECTED = json.loads((ROOT / "paths.json").read_text(encoding="utf-8"))
SAMPLE = b"demo-config-1701"


def check_paths(steps, template):
    """Compare parent chains, never wall clock order across concurrent slots."""
    by_id = {s["activation_id"]: s for s in steps}
    assert len(steps) == len(by_id)
    parents = {s["parent_activation_id"] for s in steps}
    paths = []
    for ident in by_id.keys() - parents:
        path = []
        while ident:
            row = by_id[ident]
            path.append(row["node_id"])
            ident = row["parent_activation_id"]
            assert len(path) <= len(steps)
        paths.append(path[::-1])
    assert sorted(paths) == sorted(EXPECTED[template])


def node(ident, kind, **kwargs):
    return {"id": ident, "name": ident, "kind": kind, **kwargs}


def end(ident="end", outcome="success"):
    return node(ident, "End", outcome=outcome)


def edge(src, dst, port="Next"):
    return {"id": src + "-" + port, "from_id": src, "to_id": dst, "port": port}


def document(nodes, edges):
    starts = [{"id": n["id"], "active": True} for n in nodes if n["kind"] == "Start"]
    return {"schema_version": "Graph/v1", "starts": starts, "nodes": nodes, "edges": edges}


def action(module):
    return document([node("start", "Start"), node("act", "Action", module_id=module),
                     end(), end("bad", "failure")],
                    [edge("start", "act"), edge("act", "end"), edge("act", "bad", "Error")])


def test_p01_p02_drafts_and_conflict(api):
    doc = bind("fork", api.ids)
    doc["edges"].pop()
    gid = api.draft(doc)
    api.call("POST", f"graphs/{gid}/publish", {"revision": 1}, status=422)
    errors = api.post(f"graphs/{gid}/validate", revision=1)["issues"]
    assert any((e["node_id"], e["port"]) == ("read", "Error") for e in errors)
    bad = document([node("start", "Start"), node("loop", "Jump"), node("jump", "Jump")],
                   [edge("start", "loop"), edge("loop", "loop"), edge("jump", "gone")])
    bad["starts"][0]["active"] = False
    data = {"revision": 1, "document": bad}
    assert api.call("PUT", f"graphs/{gid}/draft", data)["revision"] == 2
    reply = api.call("PUT", f"graphs/{gid}/draft", data, status=409)
    assert reply["details"]["revision"] == 2
    errors = api.post(f"graphs/{gid}/validate", revision=2)["issues"]
    assert {"cycle", "no_active_start", "missing_target"} <= {e["code"] for e in errors}
    api.call("POST", "previews", {"graph_id": gid, "revision": 1,
                                 "sha256": api.samples[SAMPLE]}, status=409)


def test_p03_p07_p08_parallel_identical_children(api):
    gid, version = api.publish(bind("fork", api.ids))
    api.activate(gid, version)
    run = api.start(b"original")
    first = api.get(f"runs/{run}/steps?limit=2")
    rest = api.get(f"runs/{run}/steps?cursor=" + str(first["next_cursor"]))
    rows = first["items"] + rest["items"]
    assert [s["seq"] for s in rows] == sorted({s["seq"] for s in rows})
    assert {s["node_id"] for s in rows if s["kind"] == "Start"} == {"one", "two"}
    check_paths(rows, "fork")
    reads = [s for s in rows if s["node_id"] == "read"]
    assert len({s["artifact_id"] for s in reads}) == 3
    assert Counter(s["sha256"] for s in reads)[hashlib.sha256(b"equal").hexdigest()] == 2
    values = api.get(f"runs/{run}/results")["items"]
    assert sorted(r["value"] for r in values if r["node_id"] == "read") == ["equal", "equal", "original"]
    assert len(api.get(f"runs/{run}/results?start_id=two")["items"]) == 1
    filtered = api.get(f"runs/{run}/steps?artifact_id=" + reads[0]["artifact_id"])["items"]
    assert {s["artifact_id"] for s in filtered} == {reads[0]["artifact_id"]}
    assert len(api.get(f"files/{hashlib.sha256(b'original').hexdigest()}/runs")["items"]) == 1


def test_p04_any_all_and_yara_error(api):
    nodes, edges = [end(), end("bad", "failure")], []
    for mode in ("ANY", "ALL"):
        nodes += [node("root"+mode, "Start"),
                  node(mode, "YaraCondition", rule_ids=[api.ids["A"], api.ids["B"]], policy=mode)]
        edges += [edge("root"+mode, mode), edge(mode, "end", "Match"),
                  edge(mode, "end", "Default"), edge(mode, "bad", "Error")]
    gid = api.draft(document(nodes, edges))
    for sample, hits in ((b"other", 0), (b"demo", 1), (SAMPLE, 2)):
        preview = api.preview(gid, api.samples[sample])
        checks = {s["node_id"]: s for s in preview["items"] if s["kind"] == "YaraCondition"}
        assert checks["ANY"]["port"] == ("Match" if hits else "Default")
        assert checks["ALL"]["port"] == ("Match" if hits == 2 else "Default")
        for row in checks.values():
            assert len(row["output"]["matches"]) == hits
    # Finite, deliberately slow scan as in the sandbox suite. Validation only compiles it.
    slow = api.publish_source("rules", "bounded", """rule bounded {
        condition: for all i in (1..2000000000) : (uint8(i % filesize) < 128)
    }""")
    nodes = [node("start", "Start"), node("scan", "YaraCondition", rule_ids=[slow], policy="ANY"),
             end("handled"), end("unexpected", "failure")]
    edges = [edge("start", "scan"), edge("scan", "unexpected", "Default"),
             edge("scan", "unexpected", "Match"), edge("scan", "handled", "Error")]
    failed = api.preview(api.draft(document(nodes, edges)), api.samples[b"other"])["items"][1]
    assert failed["port"] == "Error" and failed["error_code"] == "yara_timeout"


def test_p05_python_routes_and_errors(api):
    source = """def run(path, meta, prev):
    data = open(path, 'rb').read().decode()
    if data == 'exception':
        raise ValueError()
    return {'demo': True, 'other': False}.get(data, data)
"""
    rid = api.publish_source("modules", "route", source, purpose="condition", routes=["zip"])
    nodes = [node("start", "Start"), node("test", "PythonCondition", module_id=rid), end()]
    edges = [edge("start", "test")] + [edge("test", "end", p) for p in ("Default", "Match", "Error", "zip")]
    gid = api.draft(document(nodes, edges))
    for sample, port in ((b"demo", "Match"), (b"other", "Default"), (b"zip", "zip"),
                         (b"exception", "Error"), (b"missing", "Error")):
        trace = api.preview(gid, api.samples[sample])["items"]
        assert trace[1]["port"] == port
        assert len({s["artifact_id"] for s in trace}) == 1
        assert trace[2]["node_id"] == "end"


def test_p06_keep_results_after_branch_failure(api):
    fail = api.publish_source("modules", "fail", "def run(path, meta, prev):\n    raise ValueError()")
    doc = bind("config", api.ids)
    doc["nodes"].append(node("fail", "Action", module_id=fail))
    next(e for e in doc["edges"] if e["id"] == "describe-Next")["to_id"] = "fail"
    doc["edges"] += [edge("fail", "bad", "Error"), edge("fail", "done")]
    api.activate(*api.publish(doc))
    run = api.start(SAMPLE + b"-error", "failed")
    results = api.get(f"runs/{run}/results")["items"]
    assert [(r["kind"], r["node_id"]) for r in results] == [
        ("json", "extract"), ("text", "describe")
    ]
    assert results[0]["value"] == {"tag": "demo-config-1701-error", "build": 1701}
    assert results[1]["value"] == results[0]["value"]["tag"]
    trace = api.get(f"runs/{run}/steps")["items"]
    assert trace[-1]["node_id"] == "bad" and trace[-2]["port"] == "Error"


def zipped(name, data):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w") as archive:
        archive.writestr(name, data)
    return buffer.getvalue()


def test_p07_recursive_and_empty(api):
    api.activate(*api.publish(action("zip_recursive")))
    run = api.start(zipped("inner.zip", zipped("data.txt", b"equal")))
    rows = api.get(f"runs/{run}/steps")["items"]
    detail = api.get(f"runs/{run}/steps/" + rows[1]["activation_id"])
    root, inner, leaf = sorted(detail["artifacts"], key=lambda a: a["depth"])
    assert inner["parent_artifact_id"] == root["artifact_id"]
    assert not inner["emit"] and leaf["emit"]
    assert leaf["parent_artifact_id"] == inner["artifact_id"]
    assert rows[-1]["artifact_id"] == leaf["artifact_id"]
    empty = api.publish_source("modules", "empty", """def run(path, meta, prev):
    from afr_sdk import ArtifactBatch
    return ArtifactBatch('finished')
""")
    api.activate(*api.publish(action(empty)))
    run = api.start(b"nothing")
    steps = api.get(f"runs/{run}/steps")["items"]
    assert len(steps) == 2 and steps[-1]["reason"] == "empty_output"
    assert api.get(f"runs/{run}/results")["items"][0]["value"] == "finished"
    assert api.post("yara/assemble", run_id=run, activation_id=steps[-1]["activation_id"])["text"] == ""


def test_p09_p10_group_returns_and_depth(api):
    group = document([node("scan", "YaraCondition", rule_ids=[api.ids["A"]], policy="ANY"),
                      node("yes", "Return", port="detected"), node("no", "Return", port="clean")],
                     [edge("scan", "yes", "Match"), edge("scan", "no", "Default"),
                      edge("scan", "no", "Error")])
    group.update(entry_id="scan", outputs=["detected", "clean"])
    _, inner = api.publish(group, "groups")
    outer = document([node("inside", "Group", group_id=inner), node("exit", "Return", port="exit")],
                     [edge("inside", "exit", "detected"), edge("inside", "exit", "clean")])
    outer.update(entry_id="inside", outputs=["exit"])
    _, nested = api.publish(outer, "groups")
    doc = document([node("one", "Start"), node("two", "Start"),
                    node("split", "Action", module_id=api.ids["split"]),
                    node("first", "Group", group_id=inner), node("second", "Group", group_id=inner),
                    end("found"), end("unmatched"), end("error", "failure")],
                   [edge("one", "first"), edge("two", "split"), edge("split", "error", "Error"),
                    edge("split", "second"), edge("first", "found", "detected"),
                    edge("first", "error", "clean"), edge("second", "error", "detected"),
                    edge("second", "unmatched", "clean")])
    api.activate(*api.publish(doc, group_depth=1))
    run = api.start(b"demo-groups")
    steps = api.get(f"runs/{run}/steps")["items"]
    assert sorted(s["instance_path"] for s in steps if s["kind"] == "Return") == [
        ["first"], ["second"], ["second"]
    ]
    ends = [s for s in steps if s["kind"] == "End"]
    assert sorted(s["node_id"] for s in ends) == ["found", "unmatched", "unmatched"]
    for s in ends:
        assert api.post("yara/assemble", run_id=run, activation_id=s["activation_id"])["text"] == RULES["A"]
    deep = document([node("start", "Start"), node("wrapper", "Group", group_id=nested), end()],
                    [edge("start", "wrapper"), edge("wrapper", "end", "exit")])
    api.activate(*api.publish(deep, group_depth=1))
    failed = api.start(b"group-depth", expected="failed")
    assert api.get("runs/" + failed)["error_code"] == "group_depth"


def test_p11_ordered_conditions(api):
    doc = bind("priority", api.ids)
    gid = api.draft(doc)
    check_paths(api.preview(gid, api.samples[SAMPLE])["items"], "priority")
    doc["ordered_sets"][0]["conditions"].reverse()
    changes = {"main-Next": "beta", "beta-Default": "alpha", "alpha-Default": "skip"}
    for e in doc["edges"]:
        if e["id"] in changes:
            e["to_id"] = changes[e["id"]]
    api.call("PUT", f"graphs/{gid}/draft", {"revision": 1, "document": doc})
    check_paths(api.preview(gid, api.samples[SAMPLE], revision=2)["items"], "reversed")
    doc["starts"].append({"id": "extra", "active": True})
    doc["nodes"].append(node("extra", "Start"))
    doc["edges"].append(edge("extra", "alpha"))
    api.call("PUT", f"graphs/{gid}/draft", {"revision": 2, "document": doc})
    issues = api.post(f"graphs/{gid}/validate", revision=3)["issues"]
    assert any(e["code"] == "ordered_set" and e["row_id"] == "list" for e in issues)


def test_p12_p15_p16_versions_paths_and_history(api):
    gid, version = api.publish(bind("config", api.ids))
    other = api.publish(bind("priority", api.ids))
    api.activate(gid, version)
    item = api.upload(SAMPLE + b"-history")
    api.activate(*other)
    api.call("POST", f"graphs/{gid}/versions/{version}/activate",
             {"expected_version_id": version}, status=409)
    run = item["run_id"]
    assert api.wait("runs", run)["version"] == version
    steps = api.get(f"runs/{run}/steps")["items"]
    check_paths(steps, "config")
    assert api.upload(SAMPLE + b"-history")["status"] == "duplicate"
    replay = api.call("POST", f'files/{item["sha256"]}/reanalyze', key=uuid4().hex)
    assert api.wait("runs", replay["run_id"])["version"] == other[1]
    expected = "\n\n".join(RULES[key] for key in "ABCA")
    assert api.post("yara/assemble", run_id=run, activation_id=steps[-1]["activation_id"])["text"] == expected
    ref = {"graph_id": gid, "version_id": version, "node_id": "done", "instance_path": []}
    options = api.post("yara/paths", **ref)
    assert not options["complete"]
    assert {e["edge_id"] for e in options["options"]} == {"off-Next", "describe-Next"}
    for choice, text in (("describe-Next", expected), ("off-Next", "")):
        path = api.post("yara/paths", **ref, path=[{"edge_id": choice, "instance_path": []}])
        assert path["complete"]
        assert api.post("yara/assemble", **ref, path=path["path"])["text"] == text
    api.call("POST", "yara/assemble", {**ref, "path": [{"edge_id": "forged", "instance_path": []}]},
             status=422)


def test_p14_sibling_failure_and_global_budget(api):
    doc = document([node("one", "Start"), node("two", "Start"),
                    node("job", "Action", module_id=api.ids["inspect"]),
                    end(), end("bad", "failure")],
                   [edge("one", "bad"), edge("two", "job"),
                    edge("job", "end"), edge("job", "bad", "Error")])
    api.activate(*api.publish(doc))
    run = api.start(b"still-process-me", expected="failed")
    values = api.get(f"runs/{run}/results")["items"]
    assert [r["value"] for r in values] == ["still-process-me"]
    # Each manifest fits a single call, only their aggregate exceeds 100 references.
    # Non-emitting objects also consume the persistent run budget.
    many = api.publish_source("modules", "many", """def run(path, meta, prev):
    from afr_sdk import ArtifactBatch
    from io import BytesIO
    out = ArtifactBatch(51)
    for i in range(51):
        out.add(BytesIO(b'z'), str(i), emit=False)
    return out
""")
    doc["nodes"][2]["module_id"] = many
    doc["edges"][0]["to_id"] = "job"
    api.activate(*api.publish(doc))
    run = api.start(b"combined-limit", expected="failed")
    assert api.get("runs/" + run)["error_code"] == "budget_limit"
    assert len(api.get(f"runs/{run}/results")["items"]) == 1


def test_p17_preview_access_and_history(api):
    gid = api.draft(bind("fork", api.ids))
    sha = api.samples[SAMPLE]
    before = api.get(f"files/{sha}/runs")
    login, password = "ed-" + uuid4().hex[:12], uuid4().hex
    user = api.post("users", login=login, password=password, role="editor")
    editor = type(api)(api.engine, login, password)
    try:
        body = {"graph_id": gid, "revision": 1, "sha256": sha}
        key = uuid4().hex
        preview = editor.call("POST", "previews", body, key=key, status=202)
        ident = preview["id"]
        assert editor.call("POST", "previews", body, key=key)["id"] == ident
        editor.call("POST", "previews", {**body, "sha256": api.samples[b"demo"]}, key=key, status=409)
        check_paths(editor.wait("previews", ident)["items"], "fork")
        assert api.get(f"files/{sha}/runs") == before
        api.call("GET", "runs/" + ident, status=404)
        api.call("PATCH", "users/" + user["id"], {"role": "viewer"})
        editor.call("GET", "previews/" + ident, status=403)
        editor.call("POST", "previews", body, status=403)
    finally:
        editor.client.dispose()


def test_p18_legacy_and_active_channels(api):
    assert api.get("runs/" + api.initial)["version"] == "initial-v1"
    assert [s["kind"] for s in api.get("runs/" + api.initial)["trace"]] == ["End"]
    doc = document([node("start", "Start"), end()], [edge("start", "end")])
    gid, version = api.publish(doc)
    api.activate(gid, version)
    key = api.post("keys", label="engine", days=1)["token"]
    inbox = Path(os.environ["AFR_INBOX"])
    for channel in ("web", "rest", "watcher"):
        data = ("test-" + channel).encode()
        sha = hashlib.sha256(data).hexdigest()
        if channel == "watcher":
            tmp, target = inbox / "check.part", inbox / "check.txt"
            tmp.write_bytes(data)
            tmp.rename(target)
            (inbox / "check.txt.ready").touch()
            for _ in range(100):
                if api.client.get(f"/api/v1/files/{sha}").ok:
                    break
                time.sleep(.25)
        else:
            api.upload(data, bearer=key if channel == "rest" else None)
        run, = api.get(f"files/{sha}/runs")["items"]
        assert api.wait("runs", run["run_id"])["version"] == version
        assert api.get(f"files/{sha}/uploads")["items"][0]["channel"] == channel
        assert [s["node_id"] for s in api.get(f'runs/{run["run_id"]}/steps')["items"]] == ["start", "end"]


def test_browser_graph_trace_and_results(api):
    api.activate(*api.publish(bind("config", api.ids)))
    data = SAMPLE + b"-browser"
    run = api.start(data)
    browser = api.engine.chromium.launch(executable_path=os.getenv("CHROME_PATH") or None)
    try:
        context = browser.new_context(base_url=os.environ["AFR_URL"], locale="ru-RU",
                                      storage_state=api.client.storage_state())
        page = context.new_page()
        errors = []
        page.on("pageerror", lambda exc: errors.append(str(exc)))
        sha = api.get("runs/" + run)["sha256"]
        page.goto("/#/files/" + sha)
        page.get_by_role("button", name="Трасса и результаты").click()
        expect(page.get_by_role("link", name="Версия графа")).to_have_attribute(
            "href", f"/api/v1/graphs/{api.get(f'runs/{run}/steps')['graph_id']}/versions/{api.active}"
        )
        page.get_by_role("button", name="both").click()
        expect(page.locator(".step-detail pre")).to_contain_text("matches")
        page.get_by_role("button", name="Результаты действий").click()
        expect(page.locator(".action-value")).to_have_count(2)
        expect(page.locator(".action-value pre").last).to_have_text(data.decode())
        page.get_by_role("button", name="Происхождение").last.click()
        expect(page.locator(".step-file")).to_contain_text(sha)
        page.set_viewport_size({"width": 360, "height": 780})
        assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")
        page.get_by_role("button", name="Шаги с этим файлом").click()
        expect(page.get_by_role("button", name="Сбросить фильтр")).to_be_visible()
        expect(page.locator(".action-value")).to_have_count(2)
        assert not errors
    finally:
        browser.close()
