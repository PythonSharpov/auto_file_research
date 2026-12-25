import os

import pytest
from sqlalchemy import delete

from afr.config import settings
from afr.db import Session
from afr.models import Base


@pytest.fixture(autouse=True)
def isolated_test(tmp_path, monkeypatch):
    if os.getenv("AFR_TESTING") != "1":
        pytest.fail("Run ./afr test ingest with a disposable DB, never the main instance")
    for field in ("store", "inbox"):
        directory = tmp_path / field
        directory.mkdir()
        monkeypatch.setattr(settings, field, directory)
    monkeypatch.setattr(settings, "password", "unit-test-password-only")
    monkeypatch.setattr(settings, "api_key", "unit-test-rest-key-only")
    monkeypatch.setattr(settings, "session_secret", "unit-test-sessions-only")
    monkeypatch.setattr(settings, "origins", ("http://testserver",))
    with Session.begin() as db:
        for table in reversed(Base.metadata.sorted_tables):
            db.execute(delete(table))
