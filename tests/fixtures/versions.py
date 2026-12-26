"""Bind demo graph templates to the published revision IDs in one test stack."""
import argparse
import json
from pathlib import Path
from uuid import UUID


ROOT = Path(__file__).resolve().parent
TEMPLATES = ("config", "fork", "priority")

# The actual sources deliberately include whitespace, CRLF and repeated visits.
RULES = {
    "A": '  rule A {\r\n  strings: $d = "demo" condition: $d\r\n}\r\n',
    "B": 'rule B { strings: $c = "config" condition: $c }',
    "C": 'rule C { strings: $n = "1701" condition: $n }\n',
}

MODULES = {
    "config": """def run(path, meta, prev):
    assert len(meta['conditions']) == 3 and not prev
    return {'tag': open(path, 'rb').read().decode(), 'build': meta['params']['build']}
""",
    "message": """def run(path, meta, prev):
    assert len(prev) == 1 and prev[0]['node_id'] == 'extract'
    return prev[0]['value']['tag']
""",
    "split": """def run(path, meta, prev):
    from afr_sdk import ArtifactBatch
    from io import BytesIO
    out = ArtifactBatch({'count': 2})
    for i in range(2):
        out.add(BytesIO(b'equal'), f'part-{i}.txt')
    return out
""",
    "inspect": """def run(path, meta, prev):
    data = open(path, 'rb').read().decode()
    if data == 'equal':
        assert len(prev) == 1 and prev[0]['value'] == {'count': 2}
        assert meta['sha256'] != meta['original']['sha256']
    else:
        assert not prev and meta['sha256'] == meta['original']['sha256']
    return data
""",
}


def bind(template, ids):
    graph = json.loads((ROOT / f"{template}.json").read_text(encoding="utf-8"))

    def version(key):
        return str(UUID(ids[key.removeprefix("$")])) if key.startswith("$") else key

    for node in graph["nodes"]:
        if "module_id" in node:
            node["module_id"] = version(node["module_id"])
        if "rule_ids" in node:
            node["rule_ids"] = [version(key) for key in node["rule_ids"]]
    return graph


def publish_fixtures(api):
    runtime = api.post("runtimes", name="Engine", python="3.13")
    api.wait("trials", runtime["operation_id"])
    api.environment = runtime["id"]
    ids = {key: api.publish_source("rules", key, src) for key, src in RULES.items()}
    for key, src in MODULES.items():
        ids[key] = api.publish_source("modules", key, src)
    return ids


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("template", choices=TEMPLATES)
    parser.add_argument("ids", type=Path, help="JSON object mapping source aliases to UUIDs")
    args = parser.parse_args()
    print(json.dumps(bind(args.template, json.loads(args.ids.read_text(encoding="utf-8"))),
                     ensure_ascii=False, indent=2))
