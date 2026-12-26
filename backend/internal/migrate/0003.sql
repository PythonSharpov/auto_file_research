-- Library content is append-only. A new edit always gets a new version ID.
CREATE TABLE library (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    category text NOT NULL CHECK (category IN ('modules','rules','environments','runtimes')),
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
    archived boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE revisions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    entry uuid NOT NULL REFERENCES library,
    version integer NOT NULL CHECK (version>0),
    author uuid NOT NULL REFERENCES users,
    created_at timestamptz NOT NULL DEFAULT now(),
    purpose text NOT NULL CHECK (purpose IN ('condition','action','yara','environment','runtime')),
    description text NOT NULL DEFAULT '',
    source text NOT NULL DEFAULT '',
    checksum text NOT NULL,
    routes jsonb NOT NULL DEFAULT '[]',
    environment uuid REFERENCES revisions,
    spec jsonb NOT NULL DEFAULT '{}',
    build_key text,
    UNIQUE (entry,version)
);
CREATE FUNCTION protect_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'immutable revision';
END $$;
CREATE TRIGGER immutable_revision BEFORE UPDATE OR DELETE ON revisions
    FOR EACH ROW EXECUTE FUNCTION protect_revision();

CREATE TABLE revision_state (
    revision uuid PRIMARY KEY REFERENCES revisions,
    status text NOT NULL CHECK (status IN ('draft','queued','building','checking','ready','failed')),
    error_code text NOT NULL DEFAULT '',
    manifest jsonb,
    published_at timestamptz,
    CHECK (published_at IS NULL OR status='ready')
);

-- Terminal rows outlive payload retention. They fence delayed jobs and retries.
CREATE TABLE operations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind text NOT NULL CHECK (kind IN ('trial','build','validate')),
    actor uuid NOT NULL REFERENCES users,
    required_role text NOT NULL,
    revision uuid REFERENCES revisions,
    sample varchar(64) REFERENCES files,
    request jsonb,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN
        ('queued','running','building','succeeded','failed','cancelled','expired')),
    result jsonb,
    error_code text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT now()+interval '24 hours',
    claimed_at timestamptz,
    ticket uuid,
    dispatched_at timestamptz,
    last_contact timestamptz
);
CREATE INDEX operations_cleanup ON operations (expires_at) WHERE request IS NOT NULL;
CREATE UNIQUE INDEX one_check ON operations(revision) WHERE kind IN ('build','validate') AND status IN ('queued','running','building');
CREATE TABLE library_requests (
    actor uuid NOT NULL REFERENCES users,
    path text NOT NULL,
    key text NOT NULL,
    fingerprint text NOT NULL,
    response jsonb NOT NULL,
    PRIMARY KEY (actor,path,key)
);
