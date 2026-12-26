-- Execution state is shared by the engine only. Preview IDs never enter runs,
-- batch_items or the archive result view.
CREATE TABLE executions (
    id uuid PRIMARY KEY,
    preview boolean NOT NULL,
    actor uuid NOT NULL REFERENCES users,
    sha256 varchar(64) NOT NULL REFERENCES files,
    version text NOT NULL,
    snapshot jsonb NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','running','succeeded','failed')),
    started_at timestamptz,
    deadline timestamptz,
    finished_at timestamptz,
    pending int NOT NULL DEFAULT 0 CHECK(pending>=0),
    created int NOT NULL DEFAULT 0,
    children int NOT NULL DEFAULT 0,
    bytes bigint NOT NULL DEFAULT 0,
    warnings int NOT NULL DEFAULT 0,
    error_code text NOT NULL DEFAULT ''
);
CREATE INDEX executions_deadline ON executions(deadline) WHERE status='running';
CREATE INDEX executions_version ON executions(version);
ALTER TABLE jobs
    ADD COLUMN execution_id uuid REFERENCES executions,
    ADD COLUMN external_step boolean NOT NULL DEFAULT false,
    ADD COLUMN binding jsonb;
CREATE INDEX jobs_execution ON jobs(execution_id) WHERE execution_id IS NOT NULL;
CREATE INDEX jobs_dispatch ON jobs(external_step,available_at,lease_until) WHERE execution_id IS NOT NULL;

CREATE TABLE artifacts (
    artifact_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES executions,
    parent_artifact_id uuid REFERENCES artifacts,
    producer_activation_id uuid,
    ordinal int NOT NULL,
    depth int NOT NULL,
    label text NOT NULL,
    emit boolean NOT NULL,
    sha256 varchar(64) NOT NULL,
    sha1 varchar(40) NOT NULL,
    md5 varchar(32) NOT NULL,
    size bigint NOT NULL,
    format text NOT NULL,
    header jsonb NOT NULL,
    UNIQUE (producer_activation_id,ordinal)
);
CREATE UNIQUE INDEX artifacts_root ON artifacts(run_id) WHERE parent_artifact_id IS NULL;
CREATE INDEX artifacts_parent ON artifacts(parent_artifact_id);
CREATE INDEX artifacts_hash ON artifacts(sha256);

CREATE TABLE steps (
    activation_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES executions,
    seq int NOT NULL,
    start_id text NOT NULL,
    parent_activation_id uuid REFERENCES steps,
    node_id text NOT NULL,
    kind text NOT NULL,
    instance_path text[] NOT NULL,
    artifact_id uuid NOT NULL REFERENCES artifacts,
    in_edge_id text NOT NULL,
    ordinal int NOT NULL,
    status text NOT NULL DEFAULT 'queued',
    module_id text NOT NULL,
    module_name text NOT NULL,
    module_version int,
    started_at timestamptz,
    finished_at timestamptz,
    port text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    error_code text NOT NULL DEFAULT '',
    output jsonb,
    context_head uuid REFERENCES steps,
    context_entry jsonb,
    context_bytes int NOT NULL,
    UNIQUE(run_id,seq),
    UNIQUE(parent_activation_id,in_edge_id,ordinal)
);
ALTER TABLE artifacts ADD FOREIGN KEY (producer_activation_id) REFERENCES steps;
CREATE UNIQUE INDEX steps_start ON steps(run_id,start_id) WHERE parent_activation_id IS NULL;
CREATE INDEX steps_status ON steps(run_id,status);
CREATE INDEX steps_node ON steps(node_id);
CREATE INDEX steps_artifact ON steps(artifact_id);
CREATE INDEX steps_module ON steps(module_id,module_version);
CREATE TABLE action_results (
    activation_id uuid PRIMARY KEY REFERENCES steps,
    run_id uuid NOT NULL REFERENCES executions,
    seq int NOT NULL,
    node_id text NOT NULL,
    artifact_id uuid NOT NULL REFERENCES artifacts,
    module_id text NOT NULL,
    module_version int,
    module_name text NOT NULL,
    kind text NOT NULL CHECK(kind IN ('text','json')),
    value jsonb NOT NULL,
    UNIQUE(run_id,seq)
);
CREATE INDEX actions_module ON action_results(module_id,module_version);
CREATE VIEW archive_actions AS
    SELECT a.* FROM action_results a JOIN runs r USING(run_id);
