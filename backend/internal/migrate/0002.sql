CREATE TABLE users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    login text NOT NULL UNIQUE,
    role text NOT NULL CHECK (role IN ('viewer','analyst','editor','admin','watcher','legacy_unknown')),
    enabled boolean NOT NULL DEFAULT true,
    password_hash text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO users (id,login,role,enabled) VALUES
    ('00000000-0000-0000-0000-000000000001','watcher','watcher',true),
    ('00000000-0000-0000-0000-000000000002','legacy_unknown','legacy_unknown',false);

-- Invalidate the single-operator login store. Never assign old keys to a new user.
DROP TABLE logins;
CREATE TABLE sessions (
    digest text PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id),
    csrf_token text NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expiry ON sessions (expires_at);
CREATE INDEX sessions_user ON sessions (user_id);
CREATE TABLE api_keys (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id),
    label text NOT NULL,
    digest text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX api_keys_user ON api_keys (user_id,created_at);
CREATE TABLE audit_events (
    id bigserial PRIMARY KEY,
    actor_id uuid REFERENCES users (id),
    request_id text NOT NULL,
    action text NOT NULL,
    target text NOT NULL,
    outcome text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_actor_time ON audit_events (actor_id,created_at);

ALTER TABLE batches
    ADD COLUMN actor_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000002' REFERENCES users (id),
    ADD COLUMN actor_login text NOT NULL DEFAULT 'legacy_unknown',
    DROP CONSTRAINT batches_idempotency_key_key,
    ADD UNIQUE (actor_id,idempotency_key);
ALTER TABLE batches ALTER COLUMN actor_id DROP DEFAULT, ALTER COLUMN actor_login DROP DEFAULT;
ALTER TABLE runs
    ADD COLUMN requested_by uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000002' REFERENCES users (id),
    DROP CONSTRAINT runs_idempotency_key_key,
    ADD UNIQUE (requested_by,idempotency_key);
ALTER TABLE runs ALTER COLUMN requested_by DROP DEFAULT;
CREATE INDEX batches_actor_time ON batches (actor_id,created_at,batch_id);
CREATE INDEX batch_items_file ON batch_items (sha256,batch_id,position);
CREATE INDEX runs_requester_time ON runs (requested_by,created_at);

-- An outstanding old lease remains unavailable until its original deadline.
ALTER TABLE jobs
    DROP CONSTRAINT jobs_pkey,
    ADD COLUMN job_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ADD COLUMN kind text NOT NULL DEFAULT 'run',
    ADD COLUMN task_key text,
    ADD COLUMN available_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN worker_id text;
ALTER TABLE jobs ALTER COLUMN run_id DROP NOT NULL;
UPDATE jobs AS j
SET task_key=j.run_id::text, created_at=r.created_at,
    available_at=least(r.created_at,j.lease_until),
    worker_id=CASE WHEN j.attempt>0 THEN 'legacy' ELSE NULL END
FROM runs r WHERE r.run_id=j.run_id;
ALTER TABLE jobs
    ALTER COLUMN task_key SET NOT NULL,
    ADD UNIQUE (kind,task_key),
    ADD CHECK (kind <> 'run' OR (run_id IS NOT NULL AND task_key=run_id::text));
CREATE INDEX jobs_ready ON jobs (kind,available_at,job_id);
DELETE FROM heartbeats WHERE service='worker';
