"""Validate and summarize worker intervals without printing the entire corpus."""
import hashlib
import json
from pathlib import Path
import sys

metrics = json.loads(Path(sys.argv[1]).read_text())
width = int(sys.argv[2])
rows = metrics.pop("intervals")
print("Q18", json.dumps(metrics, sort_keys=True))
assert metrics["jobs"] == metrics["depth_at_release"] == len(rows) == 100
assert metrics["workers"] == (2 if width == 4 else 1)
assert metrics["errors"] == metrics["retries"] == 0
assert 1 <= metrics["peak"] <= width and (width == 1 or metrics["peak"] > 1)
assert {row[0] for row in rows} == {
    hashlib.sha256(f"qa-{i:03d}".encode()).hexdigest() for i in range(100)
}
assert all(0 <= start < end for _, start, end in rows)
