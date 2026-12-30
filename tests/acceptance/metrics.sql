-- Per-job intervals are relative to the release of the barrier, in milliseconds.
WITH times AS (
    SELECT r.sha256, c.worker, c.attempts-1 AS retries,
      extract(epoch FROM r.started_at-g.released)*1000 AS a,
      extract(epoch FROM r.finished_at-g.released)*1000 AS b
    FROM runs r JOIN qa_completed c USING(run_id) CROSS JOIN qa_release g
), events AS (
    SELECT a AS at_ms, 1 AS delta FROM times UNION ALL SELECT b,-1 FROM times
), occupancy AS (
    SELECT sum(delta) OVER(ORDER BY at_ms,delta) AS active FROM events
)
SELECT json_build_object(
    'jobs',count(*), 'workers',count(DISTINCT worker), 'injected_ms',25,
    'peak',(SELECT max(active) FROM occupancy), 'retries',sum(retries),
    'errors',(SELECT count(*) FROM runs WHERE status<>'succeeded'),
    'depth_at_release',(SELECT depth FROM qa_release),
    'wait_p50_p95_ms',percentile_cont(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY a),
    'service_p50_p95_ms',percentile_cont(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY b-a),
    'drain_ms',max(b),
    'intervals',json_agg(json_build_array(sha256,a,b) ORDER BY a)
) FROM times;
