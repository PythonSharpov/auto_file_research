FROM python:3.12.16-slim-bookworm@sha256:632b142d1919e68b62ff253ce73cec78dc0ea7ae7809f096f50e36311ac3d0b2

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    RUFF_CACHE_DIR=/tmp/ruff \
    HOME=/tmp
WORKDIR /app
COPY requirements.txt .
RUN python -m pip install --no-cache-dir --disable-pip-version-check --only-binary=:all: -r requirements.txt \
    && python -m pip check
COPY . .
USER 10001:10001
EXPOSE 8000
CMD ["python", "-m", "uvicorn", "afr.main:app", "--host", "0.0.0.0", "--port", "8000", "--no-access-log"]
