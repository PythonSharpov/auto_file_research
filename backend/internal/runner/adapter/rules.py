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
    except yara.Error:
        # Never pass a compiler message containing user-supplied text outside.
        # If a set fails, identify its entry under the same wall-clock limit.
        for rule in rules:
            try:
                yara.compile(source=rule["source"], includes=False)
            except yara.Error as exc:
                line = re.search(r"line\s+(\d+)", str(exc))
                return sdk.send(error_code="yara_syntax", rule_id=rule["id"],
                                line=int(line[1]) if line else 0)
        sdk.send(error_code="yara_syntax")
