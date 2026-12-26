"""Coordinate a real restart with the isolated CLI. Only an operation UUID crosses runs."""
import os
import sys
from pathlib import Path
from uuid import UUID

from test_runtime import Runtime, sync_playwright


if __name__ == "__main__":
    assert os.environ["AFR_TESTING"] == "1"
    marker = Path("/inbox/recovery.part")
    with sync_playwright() as engine:
        runtime = Runtime(engine.request.new_context(base_url=os.environ["AFR_URL"]))
        if sys.argv[1] == "start":
            runtime.env = runtime.client.get("/api/v1/runtimes").json()["items"][0]["id"]
            rev = runtime.module("import time\ntime.sleep(6)\nreturn 'recovered'")
            task = runtime.post("trials", sha256=runtime.sha, kind="action", revision=rev)
            marker.write_text(task["operation_id"])
        elif sys.argv[1] == "offline":
            catalog = runtime.client.get("/api/v1/environments").json()["items"]
            original = next(row for row in catalog if row["name"] == "Dates")
            assert original["status"] == "ready"
            updated = runtime.post("environments", name=original["name"],
                                   entry_id=original["entry_id"], python="3.13",
                                   requirements="packaging==24.2")
            runtime.wait(updated, "runner_unavailable")
            get_version = lambda key: runtime.client.get("/api/v1/environments/" + key).json()
            assert get_version(updated["id"])["status"] == "failed"
            old = get_version(original["id"])
            assert old["status"] == "ready" and old["manifest"] == original["manifest"]
            print("R03: offline build failed, previous environment still ready")
        else:
            result = runtime.wait({"operation_id": str(UUID(marker.read_text()))})
            assert result["attempt"] == 2, result
            assert result["payload"]["result"]["value"] == "recovered"
            assert runtime.trial("yara", source="rule ok { condition: true }")["payload"]["route"] == "Match"
            print("R10: runner restarted, second attempt committed, subsequent trial passed")
