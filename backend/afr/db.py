from sqlalchemy import create_engine, func
from sqlalchemy.dialects.postgresql import insert
from sqlalchemy.orm import sessionmaker

from .config import settings
from .models import Heartbeat

engine = create_engine(
    settings.database_url, pool_pre_ping=True, connect_args={"connect_timeout": 5}
)
Session = sessionmaker(bind=engine, expire_on_commit=False)


def heartbeat(service: str, detail: dict) -> None:
    with Session.begin() as session:
        stmt = insert(Heartbeat).values(service=service, detail=detail)
        session.execute(
            stmt.on_conflict_do_update(
                index_elements=["service"], set_={"detail": detail, "last_seen": func.now()}
            )
        )
