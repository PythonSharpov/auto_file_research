-- Only loaded by the temporary width-1/4 Compose profiles. No production hooks.
CREATE SEQUENCE qa_scan_order;
CREATE SEQUENCE qa_run_order;
CREATE TABLE qa_completed (run_id uuid PRIMARY KEY, attempts integer, worker text);
CREATE FUNCTION qa_gate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path=pg_catalog,public AS $$
BEGIN
    IF NEW.kind='run' AND nextval('qa_run_order')<=100 THEN
        NEW.available_at := 'infinity';
    ELSIF NEW.kind='yara_search' AND nextval('qa_scan_order')>4 THEN
        NEW.available_at := 'infinity';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER qa_hold BEFORE INSERT ON jobs FOR EACH ROW EXECUTE FUNCTION qa_gate();

-- Keep the trivial initial End visible on both profiles for a fixed 25 ms.
-- Account for this artificial cost explicitly in the report.
CREATE FUNCTION qa_interval() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path=pg_catalog,public AS $$
BEGIN
    IF NEW.status='succeeded' AND OLD.status='running' THEN
        PERFORM pg_sleep(0.025);
        NEW.finished_at := clock_timestamp();
        INSERT INTO qa_completed SELECT run_id,attempt,worker_id FROM jobs
            WHERE run_id=NEW.run_id AND kind='run';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER qa_end BEFORE UPDATE OF status ON runs FOR EACH ROW EXECUTE FUNCTION qa_interval();
