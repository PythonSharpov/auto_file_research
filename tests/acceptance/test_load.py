"""Two separate stacks receive exactly the same requests, with no network retries."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
from pathlib import Path
import threading
import time

from acceptance.delivery import deliver
from editor.conftest import admin_api, playwright_engine

EVIDENCE = Path("/evidence")


def test_parallel_delivery(admin_api):
    # Each client uses a separate key and connection. One barrier per set of ten copies.
    tokens = [admin_api.post("keys", label=f"client-{i}", days=1)["token"] for i in range(10)]
    gates = [threading.Barrier(10) for _ in range(100)]

    def send(n):
        file, client = divmod(n, 10)
        data = f"qa-{file:03d}".encode()
        receipt = deliver(tokens[client], [(f"{n}.txt", data)], f"qa-{n}", gates[file])
        item, = receipt["items"]
        assert item["sha256"] == hashlib.sha256(data).hexdigest()
        return receipt["batch_id"], item["status"], item["run_id"]

    start = time.monotonic()
    with ThreadPoolExecutor(max_workers=10) as pool:
        results = list(pool.map(send, range(1000)))
    assert len({i[0] for i in results}) == 1000
    assert Counter(i[1] for i in results) == {"new": 100, "duplicate": 900}
    assert sorted(Counter(i[2] for i in results).values()) == [10] * 100
    sample = {n: results[n] for n in (0, 1, 50, 879, 999)}
    (EVIDENCE / "receipts.json").write_text(json.dumps(sample))
    print(f"Q18 1000 receipts in {time.monotonic()-start:.3f}s")


def test_replay_after_drain(admin_api):
    # Same subject and Idempotency-Key. No credentials shared across containers.
    token = admin_api.post("keys", label="replay", days=1)["token"]
    sample = json.loads((EVIDENCE / "receipts.json").read_text())
    assert len(sample) == 5
    for n, expected in sample.items():
        data = f"qa-{int(n)//10:03d}".encode()
        receipt = deliver(token, [(f"{n}.txt", data)], f"qa-{n}")
        item, = receipt["items"]
        assert [receipt["batch_id"], item["status"], item["run_id"]] == expected
    print("Q18 five delivery replays after drain returned identical receipts")


def test_progress_during_scan(admin_api):
    # A test DB trigger holds jobs 5..100 until cancellation. Do not depend on runner speed.
    job = admin_api.post("search/yara", source='rule Synthetic { strings: $a = "qa-" condition: $a }')
    path = "search/yara/" + job["job_id"]
    assert admin_api.get(path)["total"] == 100
    item = admin_api.upload(b"qa-100")
    assert item["status"] == "new"
    admin_api.wait("runs", item["run_id"])
    deadline = time.monotonic() + 120
    while True:
        summary = admin_api.get(path)
        if summary["remaining"] <= 96:
            break
        assert time.monotonic() < deadline, summary
        time.sleep(.2)
    assert (summary["matched"], summary["errors"], summary["remaining"]) == (4, 0, 96)
    for _ in range(2):
        end = admin_api.post(path + "/cancel")
        assert end["total"] == end["matched"] + end["cancelled"] == 100
        assert end["cancelled"] == 96 and end["remaining"] == end["errors"] == end["unmatched"] == 0
    hits = admin_api.get(path + "/results?outcome=match")["items"]
    assert len(hits) == 4 and all(h["sha256"] != item["sha256"] for h in hits)
    (EVIDENCE / "scan.json").write_text(json.dumps({
        "job": job["job_id"], "hits": sorted(h["sha256"] for h in hits)
    }))
    print("Q19 snapshot=100 complete=4 cancelled=96; run 101 succeeded")


def test_cancelled_scan_after_restart(admin_api):
    saved = json.loads((EVIDENCE / "scan.json").read_text())
    path = "search/yara/" + saved["job"]
    end = admin_api.get(path)
    assert (end["total"], end["matched"], end["cancelled"], end["remaining"]) == (100, 4, 96, 0)
    hits = admin_api.get(path + "/results?outcome=match")["items"]
    assert sorted(h["sha256"] for h in hits) == saved["hits"]
