-- A durable scan has its own identity, unrelated to a run or a queue lease.
CREATE TABLE search_jobs (
    job_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    author_id uuid NOT NULL REFERENCES users,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    source text NOT NULL CHECK (octet_length(source) BETWEEN 1 AND 262144),
    engine text NOT NULL,
    total bigint NOT NULL DEFAULT 0,
    matched bigint NOT NULL DEFAULT 0,
    unmatched bigint NOT NULL DEFAULT 0,
    errors bigint NOT NULL DEFAULT 0,
    cancelled bigint NOT NULL DEFAULT 0,
    remaining bigint GENERATED ALWAYS AS (total-matched-unmatched-errors-cancelled) STORED,
    CHECK (least(matched,unmatched,errors,cancelled,remaining)>=0)
);
CREATE TRIGGER immutable_scan BEFORE UPDATE OF job_id,author_id,created_at,source,engine OR DELETE
    ON search_jobs FOR EACH ROW EXECUTE FUNCTION protect_revision();
CREATE INDEX search_jobs_history ON search_jobs(created_at,job_id);

-- Membership is captured once. Pending rows have no outcome. Keep terminal
-- keys and timestamps after the corresponding queue entries are removed.
CREATE TABLE search_results (
    job_id uuid NOT NULL REFERENCES search_jobs,
    sha256 varchar(64) NOT NULL REFERENCES files,
    checked_at timestamptz,
    outcome text CHECK (outcome IN ('match','no_match','error','cancelled')),
    rules text[] NOT NULL DEFAULT '{}',
    error_code text NOT NULL DEFAULT '',
    duration_ms bigint NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    PRIMARY KEY (job_id,sha256),
    CHECK ((outcome IS NULL) = (checked_at IS NULL)),
    CHECK ((outcome IS NOT DISTINCT FROM 'error') = (error_code <> '')),
    CHECK ((outcome IS NOT DISTINCT FROM 'match') = (cardinality(rules) > 0))
);
CREATE INDEX search_results_outcome ON search_results(job_id,outcome,sha256);
CREATE INDEX search_results_original ON search_results(sha256,checked_at);
CREATE INDEX jobs_scan ON jobs(available_at,job_id) WHERE kind='yara_search';
