\set ON_ERROR_STOP on
-- Do not grant the application writes to either migration journal.
REVOKE UPDATE, DELETE ON public.audit_events FROM afr_app;

DO $$
BEGIN
    IF has_schema_privilege('afr_app', 'public', 'CREATE')
       OR has_database_privilege('afr_app', 'afr', 'CREATE')
       OR has_table_privilege('afr_app', 'public.alembic_version', 'INSERT, UPDATE, DELETE')
       OR has_table_privilege('afr_app', 'public.schema_migrations', 'INSERT, UPDATE, DELETE')
       OR NOT has_table_privilege('afr_app', 'public.schema_migrations', 'SELECT')
       OR has_table_privilege('afr_app', 'public.audit_events', 'UPDATE, DELETE')
       OR NOT has_table_privilege('afr_app', 'public.audit_events', 'INSERT')
       OR NOT has_sequence_privilege('afr_app', 'public.audit_events_id_seq', 'USAGE')
       OR NOT has_table_privilege('afr_app', 'public.alembic_version', 'SELECT')
       OR pg_has_role('afr_app', 'afr_owner', 'MEMBER')
       OR EXISTS (
           SELECT FROM pg_roles WHERE rolname = 'afr_app'
               AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
       ) THEN
        RAISE EXCEPTION 'Unsafe database privileges for afr_app';
    END IF;
    IF NOT EXISTS (SELECT FROM pg_extension WHERE extname = 'pg_trgm') THEN
        RAISE EXCEPTION 'Missing pg_trgm';
    END IF;
    IF to_regclass('public.search_trigrams') IS NULL OR
       NOT EXISTS (SELECT FROM public.search_state WHERE NOT building AND normalization=1) THEN
        RAISE EXCEPTION 'Search index incomplete';
    END IF;
    IF EXISTS (
        SELECT FROM pg_tables t
        WHERE schemaname = 'public' AND tablename NOT IN ('alembic_version', 'schema_migrations', 'audit_events')
          AND (tableowner <> 'afr_owner' OR EXISTS (
              SELECT FROM unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) privilege_name
              WHERE NOT has_table_privilege('afr_app', format('public.%I', t.tablename), privilege_name)
          ))
    ) THEN
        RAISE EXCEPTION 'Unexpected table owner or missing DML privileges';
    END IF;
END $$;
