"""Audit the rendered Compose configuration before starting a disposable project."""
import json
from pathlib import Path
import re
import sys


def require(ok, message):
    if not ok:
        raise SystemExit(message)


config = json.load(sys.stdin)
project, root, scratch, evidence = sys.argv[1:]
root, scratch, evidence = map(Path, (root, scratch, evidence))
require(re.fullmatch("afr-test-[0-9a-f]{16}", project) and config["name"] == project, "Unexpected project")
require(re.fullmatch(r"/tmp/afr-test\.[A-Za-z0-9]{10}", str(scratch)), "Unexpected scratch directory")
require(evidence.resolve().is_relative_to(root / "test-results"), "Evidence must stay within test-results")
inbox = scratch / "inbox"
require(inbox.resolve() == inbox and not any(inbox.iterdir()), "Expected an empty private inbox")
require(set(config["volumes"]) == {"database", "children", "originals"}, "Unexpected volumes")
for key, volume in config["volumes"].items():
    require(not volume.get("external") and volume["name"] == project + "_" + key, "Non-test volume")
for service, cfg in config["services"].items():
    for mount in cfg.get("volumes", []):
        if mount["type"] == "volume":
            require(mount["source"] in config["volumes"], "Unscoped volume")
        else:
            require(mount["type"] == "bind", "Unknown mount")
            src = Path(mount["source"]).resolve()
            if mount["target"] == "/inbox":
                require(src == inbox and service in {"browser", "watcher"}, "Unexpected inbox")
            elif mount["target"] == "/evidence":
                require(src == evidence and service == "browser", "Unexpected evidence path")
            else:
                require(src.is_relative_to(root) and mount.get("read_only"), "Unexpected writable source")
    for port in cfg.get("ports", []):
        require(port.get("host_ip") == "127.0.0.1" and str(port.get("published", 0)) == "0",
                "Tests require ephemeral loopback ports")
print(f"{project}: private volumes, empty inbox, ephemeral loopback ports verified")
