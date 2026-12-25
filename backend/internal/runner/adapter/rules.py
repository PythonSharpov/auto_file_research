import re

import yara
import afr_sdk as sdk


def match(req, sample):
    rules = req["rules"]
    if not rules:
        return sdk.send(error_code="empty_rules")
    sources = {"r" + r["id"].replace("-", ""): r["source"] for r in rules}
    try:
        compiled = yara.compile(sources=sources, includes=False)
        found = {}
        if "metadata" in req:
            for hit in compiled.match(filepath=sample, timeout=8):
                found.setdefault(hit.namespace, []).append(hit.rule)
        sdk.send(payload=found)
    except yara.TimeoutError:
        sdk.send(error_code="yara_timeout")
    except yara.Error as exc:
        line = re.search(r"line\s+(\d+)", str(exc))
        sdk.send(error_code="yara_syntax", line=int(line[1]) if line else 0)
