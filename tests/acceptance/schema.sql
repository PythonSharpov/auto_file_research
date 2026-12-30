-- Fresh archive metadata only. Never print data, roles or connection details.
SELECT 'PostgreSQL ' || current_setting('server_version');
SELECT extname || ' ' || extversion FROM pg_extension WHERE extname='pg_trgm';
SELECT 'schema ' || max(version) FROM schema_migrations;
DO $$
DECLARE
    expected text;
BEGIN
    IF (SELECT max(version) FROM schema_migrations) IS DISTINCT FROM '0007'
        OR NOT EXISTS (SELECT FROM pg_extension WHERE extname='pg_trgm'
                       AND extnamespace='public'::regnamespace) THEN
        RAISE EXCEPTION 'Missing schema 0007 or public.pg_trgm';
    END IF;
    FOREACH expected IN ARRAY ARRAY['files_md5','files_sha1','batches_time','batch_items_run',
            'steps_finished','search_by_file','search_by_time','search_by_run','search_trigrams']
    LOOP
        IF NOT EXISTS (SELECT FROM pg_index WHERE indexrelid=to_regclass('public.' || expected)
                AND indisvalid AND indisready) THEN
            RAISE EXCEPTION 'Missing or invalid index %', expected;
        END IF;
    END LOOP;
END $$;
SELECT pg_get_indexdef('public.search_trigrams'::regclass);
