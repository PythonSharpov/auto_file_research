import io
from concurrent.futures import ThreadPoolExecutor

import pytest

from afr import storage
from afr.config import settings
from afr.storage import CHUNK_SIZE, Rejected, discard, object_path, publish, stage


def test_known_hashes_and_object_location():
    staged = stage(io.BytesIO(b"abc"), "example.exe")
    assert staged.size == 3
    assert staged.md5 == "900150983cd24fb0d6963f7d28e17f72"
    assert staged.sha1 == "a9993e364706816aba3e25717850c26c9cd0d89d"
    assert staged.sha256 == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
    assert staged.format == "UTF-8"
    dest = object_path(staged.sha256)
    assert dest == settings.store / "objects" / "ba" / "78" / staged.sha256
    assert not dest.exists()
    publish(staged)
    discard(staged)
    assert not staged.temp.exists()
    assert dest.read_bytes() == b"abc"


def test_empty_and_malformed_are_still_stored():
    for data, status in [(b"", "empty"), (b"\x89PNG\r\n\x1a\n", "incomplete")]:
        staged = stage(io.BytesIO(data), "wrong.pdf")
        assert staged.parse_status == status
        publish(staged)
        assert object_path(staged.sha256).read_bytes() == data


@pytest.mark.parametrize(
    "name",
    ["", ".", "..", "  ", "../x", "/tmp/file", "a\\b", "C:x", "a\x00b", "a\nb", "x" * 256],
)
def test_reject_invalid_names(name):
    with pytest.raises(Rejected, match="invalid_name"):
        stage(io.BytesIO(b"abc"), name)
    with pytest.raises(ValueError):
        object_path(name)


def test_one_pass_budget_and_partial_cleanup(monkeypatch):
    class Stream(io.BytesIO):
        def read(self, n):
            assert 0 < n <= CHUNK_SIZE
            return super().read(n)

        def seek(self, *args):
            raise AssertionError("stream must not be rewound")

    monkeypatch.setattr(settings, "max_file_bytes", CHUNK_SIZE)
    discard(stage(Stream(bytes(CHUNK_SIZE)), "at-limit"))
    with pytest.raises(Rejected, match="file_too_large"):
        stage(Stream(bytes(CHUNK_SIZE + 1)), "over-limit")
    assert not list((settings.store / "tmp").iterdir())


def test_io_failure_preserves_nothing_partial(monkeypatch):
    def fail(_):
        raise OSError("no space")

    # Create the staging directory before injecting the flush error.
    discard(stage(io.BytesIO(), "first"))
    with monkeypatch.context() as patch:
        patch.setattr(storage.os, "fsync", fail)
        with pytest.raises(OSError, match="no space"):
            stage(io.BytesIO(b"abc"), "second")
    assert not list((settings.store / "tmp").iterdir())


def test_parallel_publish_and_conflicting_destination():
    staged = [stage(io.BytesIO(b"same"), str(i)) for i in range(8)]
    with ThreadPoolExecutor(max_workers=4) as executor:
        list(executor.map(publish, staged))
    dest = object_path(staged[0].sha256)
    assert dest.read_bytes() == b"same"
    assert all(not item.temp.exists() for item in staged)
    dest.write_bytes(b"diff")
    with pytest.raises(Rejected, match="object_conflict"):
        publish(stage(io.BytesIO(b"same"), "again"))
    assert dest.read_bytes() == b"diff"
