-- The single mutable document is never used directly by a worker.
CREATE TABLE graph_documents (
    id uuid PRIMARY KEY,
    category text NOT NULL CHECK (category IN ('graphs','groups')),
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
    author uuid NOT NULL REFERENCES users,
    revision integer NOT NULL CHECK (revision > 0),
    draft jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX graph_category ON graph_documents(category, id);
CREATE TABLE graph_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    graph_id uuid NOT NULL REFERENCES graph_documents,
    revision integer NOT NULL,
    snapshot jsonb NOT NULL,
    author uuid NOT NULL REFERENCES users,
    published_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (graph_id,revision)
);
CREATE TRIGGER immutable_graph BEFORE UPDATE OR DELETE ON graph_versions
    FOR EACH ROW EXECUTE FUNCTION protect_revision();

-- Explicit edges make reverse references cheap even with shared groups.
CREATE TABLE graph_groups (
    version_id uuid NOT NULL REFERENCES graph_versions,
    dependency uuid NOT NULL REFERENCES graph_versions,
    PRIMARY KEY (version_id,dependency)
);
CREATE INDEX graph_groups_usage ON graph_groups(dependency);
CREATE TABLE graph_library (
    version_id uuid NOT NULL REFERENCES graph_versions,
    dependency uuid NOT NULL REFERENCES revisions,
    PRIMARY KEY (version_id,dependency)
);
CREATE INDEX graph_library_usage ON graph_library(dependency);
CREATE TABLE graph_active (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version_id uuid NOT NULL REFERENCES graph_versions,
    actor uuid NOT NULL REFERENCES users,
    activated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

