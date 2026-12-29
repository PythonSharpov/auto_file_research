DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_extension WHERE extname='pg_trgm' AND extnamespace='public'::regnamespace) THEN
        RAISE EXCEPTION 'Install pg_trgm in public before upgrading';
    END IF;
END $$;

CREATE INDEX files_md5 ON files(md5,sha256);
CREATE INDEX files_sha1 ON files(sha1,sha256);
CREATE INDEX batches_time ON batches(created_at,batch_id);
CREATE INDEX batch_items_run ON batch_items(run_id);
CREATE INDEX steps_finished ON steps(finished_at,activation_id) WHERE finished_at IS NOT NULL;

-- Actions and graph scans share a document with their activation. No content
-- from the rule library, trial or preview tables is copied to the index.
CREATE TABLE search_documents (
    source_id text PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('files','uploads','nodes','scans')),
    sha256 varchar(64) NOT NULL REFERENCES files,
    occurred_at timestamptz NOT NULL,
    details jsonb NOT NULL,
    normalization integer NOT NULL,
    field_count integer NOT NULL
);
CREATE INDEX search_by_file ON search_documents(sha256,kind);
CREATE INDEX search_by_time ON search_documents(kind,occurred_at,source_id);
CREATE INDEX search_by_run ON search_documents((details->>'run_id'));
CREATE TABLE search_fields (
    source_id text NOT NULL REFERENCES search_documents ON DELETE CASCADE,
    ordinal integer NOT NULL,
    field text NOT NULL,
    path text NOT NULL,
    original text NOT NULL,
    normalized_text text NOT NULL,
    PRIMARY KEY (source_id,ordinal)
);
CREATE INDEX search_trigrams ON search_fields USING gin(normalized_text public.gin_trgm_ops);

-- Worklist entries disappear in the same commit that publishes their fields.
CREATE TABLE search_pending (source_id text PRIMARY KEY);
CREATE TABLE search_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    building boolean NOT NULL,
    normalization integer NOT NULL
);
INSERT INTO search_state(building,normalization) VALUES(false,0);

CREATE VIEW search_origins AS
    SELECT 'files/'||sha256 AS source_id, 'files' AS kind FROM files
    UNION ALL SELECT 'uploads/'||batch_id||'/'||position,'uploads' FROM batch_items WHERE sha256 IS NOT NULL
    UNION ALL SELECT 'nodes/'||s.activation_id,'nodes' FROM steps s JOIN runs USING(run_id)
        WHERE s.finished_at IS NOT NULL AND s.status IN ('succeeded','failed')
    UNION ALL SELECT 'scans/'||job_id||'/'||sha256,'scans' FROM search_results WHERE outcome IN ('match','no_match','error');
