-- Equivalent to Alembic revision 0001 in PR #1. Apply only on new installs.
CREATE TABLE alembic_version (
    version_num varchar(32) NOT NULL CONSTRAINT alembic_version_pkc PRIMARY KEY
);
INSERT INTO alembic_version VALUES ('0001');

CREATE TABLE batches (
    batch_id uuid PRIMARY KEY,
    channel varchar NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    idempotency_key varchar(128) UNIQUE,
    fingerprint varchar(64)
);

CREATE TABLE files (
    sha256 varchar(64) PRIMARY KEY,
    sha1 varchar(40) NOT NULL,
    md5 varchar(32) NOT NULL,
    size bigint NOT NULL,
    name varchar(255) NOT NULL,
    format varchar NOT NULL,
    mime varchar NOT NULL,
    header jsonb NOT NULL,
    parse_status varchar NOT NULL,
    warning varchar,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_files_cursor ON files (created_at, sha256);

CREATE TABLE heartbeats (
    service varchar PRIMARY KEY,
    detail jsonb NOT NULL,
    last_seen timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE logins (
    digest varchar(64) PRIMARY KEY,
    expires_at timestamptz NOT NULL
);
CREATE INDEX ix_logins_expires_at ON logins (expires_at);

CREATE TABLE runs (
    run_id uuid PRIMARY KEY,
    sha256 varchar(64) NOT NULL REFERENCES files (sha256),
    reason varchar NOT NULL CHECK (reason IN ('auto','manual')),
    status varchar NOT NULL CHECK (status IN ('queued','running','succeeded','failed')),
    version varchar NOT NULL,
    snapshot jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    trace jsonb NOT NULL,
    error_code varchar,
    idempotency_key varchar(128) UNIQUE
);
CREATE INDEX ix_run_history ON runs (sha256, created_at, run_id);
CREATE UNIQUE INDEX one_auto_run ON runs (sha256) WHERE reason='auto';

CREATE TABLE watch_entries (
    name varchar(255) PRIMARY KEY,
    fingerprint varchar(64) NOT NULL,
    batch_id uuid NOT NULL REFERENCES batches (batch_id),
    sha256 varchar(64) NOT NULL REFERENCES files (sha256),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE batch_items (
    batch_id uuid NOT NULL REFERENCES batches (batch_id),
    position integer NOT NULL,
    name varchar NOT NULL,
    status varchar NOT NULL,
    sha256 varchar(64) REFERENCES files (sha256),
    run_id uuid REFERENCES runs (run_id),
    error_code varchar,
    PRIMARY KEY (batch_id, position)
);

CREATE TABLE jobs (
    run_id uuid PRIMARY KEY REFERENCES runs (run_id),
    attempt integer NOT NULL,
    lease_until timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_jobs_lease_until ON jobs (lease_until);
