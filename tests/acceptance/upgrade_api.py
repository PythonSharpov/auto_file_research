"""HTTP probes for upgrades.sh. All storage below /proof lives only in the scratch tree."""
import hashlib
import json
import os
import sys
import time
from pathlib import Path
from uuid import uuid4

from playwright.sync_api import sync_playwright

from fixtures.http_api import API
from fixtures.versions import bind, MODULES, RULES


STATE = Path("/proof")
BASE = os.environ["AFR_URL"]
DATA = b"demo-from-04"
SHA = hashlib.sha256(DATA).hexdigest()


def old_access(engine, before):
    # Carry the actual cookie across the process and schema change, without
    # sending the old password/key or any cookie values to the test log.
    session = STATE / "session.json"
    app = engine.request.new_context(
        base_url=BASE, storage_state=None if before else session
    )
    if before:
        reply = app.post("/api/v1/auth/login", headers={"Origin": BASE},
                         data={"password": os.environ["AFR_PASSWORD"]})
        assert reply.status == 200
        app.storage_state(path=session)
    expected = 200 if before else 401
    assert app.get("/api/v1/auth/session").status == expected
    auth = {"Authorization": "Bearer " + os.environ["AFR_API_KEY"]}
    assert app.get("/api/v1/files", headers=auth).status == expected
    app.dispose()
    if not before:
        session.unlink()


def verify_legacy(api):
    deadline = time.monotonic() + 70
    while True:
        archive = api.get("files")["items"]
        assert {f["sha256"] for f in archive} == {
            hashlib.sha256(b).hexdigest() for b in (b"abc", b"xyz")
        }
        runs = [r for f in archive for r in api.get(f"files/{f['sha256']}/runs")["items"]]
        assert len(runs) == 3
        if all(r["status"] == "succeeded" for r in runs):
            break
        assert time.monotonic() < deadline, [r["status"] for r in runs]
        time.sleep(.5)
    for r in runs:
        full = api.get("runs/" + r["run_id"])
        assert full["version"] == "initial-v1" and full["trace"][0]["kind"] == "End"
    events = api.post("search/query", scope="uploads", filters={"min_size": 0})["items"]
    assert len(events) == 4 and all(e["actor_login"] == "legacy_unknown" for e in events)
    assert sum(e["channel"] == "watcher" for e in events) == 1
    api.start(b"new after schema change")
    print("PR1: two files, three End traces, four historic uploads, fresh run OK")


def capture(api, run, version, ids):
    steps = api.get(f"runs/{run}/steps")
    values = api.get(f"runs/{run}/results")["items"]
    assert steps["version"] == version
    assert len(values) == 4
    assert {v["module_id"] for v in values} == {ids["split"], ids["inspect"]}
    assert all(v["module_version"] == 1 for v in values)
    assert sorted(v["value"] for v in values if v["node_id"] == "read") == [
        DATA.decode(), "equal", "equal"
    ]
    return {"steps": steps["items"], "results": values}


def seed_graph(api):
    build = api.post("environments", name="Upgrade", python="3.13",
                     requirements="packaging==24.2")
    api.wait("trials", build["operation_id"])
    api.environment = build["id"]
    source = "    import packaging\n    assert packaging.__version__ == '24.2'\n"
    inspect = MODULES["inspect"].replace("    data =", source + "    data =")
    ids = {
        "split": api.publish_source("modules", "Split", MODULES["split"]),
        "inspect": api.publish_source("modules", "Inspect", inspect),
        "A": api.publish_source("rules", "A", RULES["A"]),
    }
    doc = bind("fork", ids)
    doc["nodes"].append(dict(id="scan", name="scan", kind="YaraCondition",
                             policy="ANY", rule_ids=[ids["A"]], x=0, y=70))
    next(e for e in doc["edges"] if e["from_id"] == "one")["to_id"] = "scan"
    for port, target in [("Match", "split"), ("Default", "done"), ("Error", "bad")]:
        doc["edges"].append(dict(id="scan-" + port, from_id="scan", to_id=target, port=port))
    gid, version = api.publish(doc)
    api.activate(gid, version)
    run = api.start(DATA)
    saved = capture(api, run, version, ids)
    saved.update(ids=ids, version=version, run=run, graph=gid)
    (STATE / "reference.json").write_text(json.dumps(saved), encoding="utf-8")
    # Ensure re-index spans at least two committed pages, without extra runs.
    for _ in range(4):
        boundary = uuid4().hex
        body = b"".join(
            (f'--{boundary}\r\nContent-Disposition: form-data; name="files"; '
             f'filename="copy{i}.txt"\r\n\r\n').encode() + DATA + b"\r\n"
            for i in range(26)
        ) + f"--{boundary}--\r\n".encode()
        response = api.client.post("/api/v1/files", data=body, headers={
            **api.headers, "Content-Type": "multipart/form-data; boundary=" + boundary
        })
        assert response.status == 202
        copies = response.json()["items"]
        assert len(copies) == 26 and all(c["status"] == "duplicate" for c in copies)
    print("V2-04: one graph, one published environment, four actions, two equal children")


def check_graph(api, restored):
    saved = json.loads((STATE / "reference.json").read_text(encoding="utf-8"))
    run, version, ids = saved["run"], saved["version"], saved["ids"]
    assert api.get("graphs")["items"][0]["active_version_id"] == version
    assert len(api.get(f"files/{SHA}/runs")["items"]) == 1
    current = capture(api, run, version, ids)
    assert current["steps"] == saved["steps"] and current["results"] == saved["results"]
    actions = api.post("search/query", scope="actions", mode="exact", query="equal")
    assert not actions["building"] and len(actions["items"]) == 2
    assert {h["activation_id"] for h in actions["items"]} == {
        a["activation_id"] for a in saved["results"] if a["value"] == "equal"
    }
    scan, = api.post("search/query", scope="scans", mode="exact", query="A")["items"]
    assert scan["scan_kind"] == "node" and scan["run_id"] == run and scan["outcome"] == "match"
    if restored:
        replay = api.call("POST", f"files/{SHA}/reanalyze", key=uuid4().hex)["run_id"]
        assert replay != run and api.wait("runs", replay)["version"] == version
        capture(api, replay, version, ids)
        assert len(api.get(f"files/{SHA}/runs")["items"]) == 2
        print("Restore: old trace and index intact, exact environment and modules executed again")
    else:
        print("V2-04: old actions and YARA searchable, original trace intact, no reanalysis")


def main(mode):
    assert os.environ["AFR_TESTING"] == "1" and BASE == "http://127.0.0.1"
    with sync_playwright() as engine:
        if mode in {"legacy", "verify-legacy"}:
            old_access(engine, mode == "legacy")
            if mode == "legacy":
                return
        app = API(engine, "admin", os.environ["AFR_TEST_PASSWORD"])
        if mode == "verify-legacy":
            verify_legacy(app)
        elif mode == "seed":
            seed_graph(app)
        else:
            assert mode in {"check", "restored"}
            check_graph(app, mode == "restored")
        app.client.dispose()


if __name__ == "__main__":
    main(sys.argv[1])
