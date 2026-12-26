import importlib
import json
import sys

sys.path.insert(0, "/input")
import afr_sdk as sdk

with open("/input/modules.json") as f:
    for module in json.load(f):
        importlib.import_module(module)
sdk.send(payload=".".join(map(str, sys.version_info[:3])))
