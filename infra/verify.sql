\set ON_ERROR_STOP on
-- Alembic creates this table during the first migration.
REVOKE INSERT, UPDATE, DELETE ON public.alembic_version FROM afr_app;

DO $$
BEGIN
    IF has_schema_privilege('afr_app', 'public', 'CREATE')
       OR has_database_privilege('afr_app', 'afr', 'CREATE')
       OR has_table_privilege('afr_app', 'public.alembic_version', 'UPDATE')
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
    IF EXISTS (
        SELECT FROM pg_tables t
        WHERE schemaname = 'public' AND tablename <> 'alembic_version'
          AND (tableowner <> 'afr_owner' OR EXISTS (
              SELECT FROM unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) privilege_name
              WHERE NOT has_table_privilege('afr_app', format('public.%I', t.tablename), privilege_name)
          ))
    ) THEN
        RAISE EXCEPTION 'Unexpected table owner or missing DML privileges';
    END IF;
END $$;
