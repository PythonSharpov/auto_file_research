"""Only available to a module inside its disposable container."""
import hashlib
import json
import os
import struct

_wire = os.fdopen(os.dup(1), "wb", buffering=0)
os.dup2(2, 1)


class Limit(Exception):
    pass


class BudgetLimit(Limit):
    pass


def frame(kind, data):
    for chunk in (struct.pack(">cI", kind, len(data)), data):
        view = memoryview(chunk)
        while view:
            view = view[_wire.write(view):]


def send(**result):
    raw = json.dumps(result, allow_nan=False, ensure_ascii=False, separators=(",", ":")).encode()
    if len(raw) > 1024 * 1024:
        raise Limit()
    frame(b"J", raw)


def validate(value, depth=0):
    if depth > 30:
        raise ValueError()
    if type(value) is dict:
        for key, child in value.items():
            if type(key) is not str:
                raise ValueError()
            validate(child, depth + 1)
    elif type(value) is list:
        for child in value:
            validate(child, depth + 1)
    elif type(value) not in (str, bool, float, int, type(None)):
        raise ValueError()


class ArtifactBatch:
    def __init__(self, value):
        self.items = []
        self.capacity = 100 - used["count"]
        self.value = value
        self.remaining = 67108864 - used["bytes"]
        self.depths = {None: used["depth"]}

    def add(self, stream, label, parent_slot=None, emit=True):
        depth = self.depths[parent_slot] + 1
        if depth > 5 or len(self.items) >= self.capacity:
            raise BudgetLimit()
        slot = f"part{len(self.items)}"
        digest = hashlib.sha256()
        size = 0
        while chunk := stream.read(min(self.remaining + 1, 65536)):
            if len(chunk) > min(self.remaining, 65536):
                raise BudgetLimit()
            size += len(chunk)
            self.remaining -= len(chunk)
            digest.update(chunk)
            frame(b"D", chunk)
        frame(b"E", b"")
        self.depths[slot] = depth
        item = dict(slot=slot, ordinal=len(self.items), size=size, label=label,
                    sha256=digest.hexdigest(), emit=emit)
        if parent_slot is not None:
            item["parent_slot"] = parent_slot
        self.items.append(item)
        return slot


def batch(value):
    replace = type(value) is ArtifactBatch
    obj = value if replace else ArtifactBatch(value)
    validate(obj.value)
    return dict(schema="ArtifactBatch/v1", mode="replace" if replace else "keep",
                result=dict(kind="text" if type(obj.value) is str else "json", value=obj.value),
                items=obj.items)
