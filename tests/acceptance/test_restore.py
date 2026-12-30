"""Fresh session on the same golden dataset after a full service restart."""
import json

from acceptance.test_golden import EVIDENCE, verify_run, verify_snapshot
from editor.conftest import admin_api, browser, page, playwright_engine, signed_in


def test_restore(page, admin_api):
    expected = json.loads((EVIDENCE / "golden.json").read_text(encoding="utf-8"))
    verify_snapshot(admin_api, expected)
    old = verify_run(admin_api, page, expected["ids"], expected["runs"]["A"], "A", "ANY")
    assert old == expected["traces"]["A"]
