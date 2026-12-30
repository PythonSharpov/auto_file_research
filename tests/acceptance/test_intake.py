"""Q02/Q03. The host restarts the watcher between the two pytest invocations."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import threading
import time

from acceptance.delivery import deliver
from acceptance.samples import A, SAMPLES, manifest
from e2e.test_browser import page, issue_key, sample
from editor.conftest import admin_api, browser, playwright_engine
from playwright.sync_api import expect


EXPECTED = json.loads(Path(__file__).with_name("manifest.json").read_text())
NAMES = ("D.txt", "short.txt", "empty.bin", "B.txt")


def identical(api):
    for name in (*NAMES, "A.txt"):
        expected = EXPECTED[name]
        ref = f"files/{expected['sha256']}"
        deadline = time.monotonic() + 40
        while True:
            uploads = api.get(ref + "/uploads")["items"]
            runs = api.get(ref + "/runs")["items"]
            if len(uploads) >= 3 and runs and runs[0]["status"] == "succeeded":
                break
            assert time.monotonic() < deadline, (name, uploads, runs)
            time.sleep(.2)
        assert len(uploads) == 3 and {u["channel"] for u in uploads} == {"web", "rest", "watcher"}
        assert len(runs) == 1 and runs[0]["reason"] == "auto"
        card = api.get(ref)
        assert all(card[k] == v for k, v in expected.items()), card
        if name == "D.txt":
            assert (card["header"]["width"], card["header"]["height"]) == (2, 3)
        if name == "short.txt":
            assert card["parse_status"] == "incomplete" and card["warning"] == "truncated_header"
    assert len(api.get("files")["items"]) == 5


def test_three_channels(page, admin_api):
    assert manifest() == EXPECTED
    assert all(b"demo-config-1701" not in v[0] for v in SAMPLES.values())
    token = issue_key(page)
    inbox = Path(os.environ["AFR_INBOX"])
    stage = inbox / "copy.part"
    stage.write_bytes(A[:4])
    time.sleep(4.5)
    assert not admin_api.get("files")["items"]
    with stage.open("ab") as out:
        out.write(A[4:])
    gate = threading.Barrier(2)
    url = "**/api/v1/files"

    def release(route):
        stage.rename(inbox / "copy.txt")
        gate.wait(timeout=30)
        route.continue_()

    page.route(url, release, times=1)
    with ThreadPoolExecutor(max_workers=1) as pool:
        future = pool.submit(deliver, token, [("copy.txt", A)], "single", gate)
        with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/files")) as req:
            page.locator("input[type=file]").set_input_files(sample("A.txt", A))
        assert req.value.json()["items"][0]["run_id"] == future.result()["items"][0]["run_id"]
    expect(page.get_by_role("link", name="Открыть", exact=True)).to_be_visible()
    group = [(name, SAMPLES[name][0]) for name in NAMES]
    with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/files")) as req:
        page.locator("input[type=file]").set_input_files([sample(*f) for f in group])
    for result, status in ((req.value.json(), "new"), (deliver(token, group, "batch"), "duplicate")):
        assert [(i["name"], i["sha256"], i["status"]) for i in result["items"]] == [
            (n, EXPECTED[n]["sha256"], status) for n in NAMES]
    for name, data in group:
        (inbox / name).write_bytes(data)
    identical(admin_api)


def test_after_restart(admin_api):
    # Give the watcher two full passes to detect accidental re-registration.
    time.sleep(6)
    identical(admin_api)
