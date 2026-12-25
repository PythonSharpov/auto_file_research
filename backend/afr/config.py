import os
from dataclasses import dataclass
from pathlib import Path


@dataclass
class Settings:
    database_url: str = os.getenv("DATABASE_URL", "postgresql+psycopg://localhost/afr")
    store: Path = Path(os.getenv("AFR_STORE", "/data"))
    inbox: Path = Path(os.getenv("AFR_INBOX", "/inbox"))
    max_file_bytes: int = int(os.getenv("AFR_MAX_FILE_BYTES", 64 * 1024**2))
    max_batch_bytes: int = int(os.getenv("AFR_MAX_BATCH_BYTES", 128 * 1024**2))
    max_files: int = int(os.getenv("AFR_MAX_FILES", 32))
    watch_seconds: float = float(os.getenv("AFR_WATCH_SECONDS", 2))
    watch_mode: str = os.getenv("AFR_WATCH_MODE", "stable")
    password: str = os.getenv("AFR_PASSWORD", "")
    api_key: str = os.getenv("AFR_API_KEY", "")
    session_secret: str = os.getenv("AFR_SESSION_SECRET", "")
    origins: tuple[str, ...] = tuple(
        x.strip()
        for x in os.getenv("AFR_ORIGINS", "http://127.0.0.1:8080,http://localhost:8080").split(",")
        if x.strip()
    )

    def __post_init__(self):
        if self.watch_mode not in {"ready", "stable"} or not 0 < self.watch_seconds <= 3600:
            raise ValueError("Invalid watch configuration")
        if min(self.max_file_bytes, self.max_batch_bytes, self.max_files) < 1:
            raise ValueError("All upload limits must be positive")

    def require_secrets(self):
        values = (self.password, self.api_key, self.session_secret)
        if min(map(len, values)) < 16 or len(set(values)) != 3:
            raise RuntimeError(
                "Set distinct AFR_PASSWORD, AFR_API_KEY and AFR_SESSION_SECRET of at least 16 characters"
            )


settings = Settings()
