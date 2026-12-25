import json
import sys
from pathlib import Path

from .main import app


def main():
    path = Path(__file__).resolve().parents[2] / "docs/contracts/openapi.json"
    content = json.dumps(app.openapi(), indent=2, ensure_ascii=False, sort_keys=True) + "\n"
    if "--check" in sys.argv:
        if not path.exists() or path.read_text(encoding="utf-8") != content:
            raise SystemExit(
                "OpenAPI changed. Run python -m afr.openapi and regenerate frontend types."
            )
    else:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8", newline="\n")


if __name__ == "__main__":
    main()
