-- Known, synthetic PR #1 records. Both names refer to the three bytes "abc".
INSERT INTO files VALUES (
    'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
    'a9993e364706816aba3e25717850c26c9cd0d89d','900150983cd24fb0d6963f7d28e17f72',
    3,'abc.txt','UTF-8','text/plain','{}','ok',NULL,'2026-01-02T03:04:05Z'
);
INSERT INTO batches VALUES
  ('10000000-0000-0000-0000-000000000001','web','2026-01-02T03:04:05Z','old-upload','abc'),
  ('10000000-0000-0000-0000-000000000002','watcher','2026-01-03T03:04:05Z',NULL,NULL);
INSERT INTO runs (run_id,sha256,reason,status,version,snapshot,trace,idempotency_key)
SELECT ('20000000-0000-0000-0000-00000000000'||i)::uuid,sha256,
       CASE i WHEN 1 THEN 'auto' ELSE 'manual' END,
       CASE i WHEN 1 THEN 'succeeded' WHEN 2 THEN 'running' ELSE 'queued' END,
       'initial-v1','{"entry_id":"end","nodes":{"end":{"kind":"End"}}}'::jsonb,
       CASE i WHEN 1 THEN '[{"kind":"End","node_id":"end"}]' ELSE '[]' END::jsonb,
       CASE WHEN i>1 THEN 'old-manual-'||i END
FROM files CROSS JOIN generate_series(1,3) i;
UPDATE runs SET started_at=now() WHERE status<>'queued';
UPDATE runs SET finished_at=now() WHERE status='succeeded';
INSERT INTO batch_items
SELECT batch_id,0, CASE channel WHEN 'web' THEN 'abc.txt' ELSE 'Копия.txt' END,
       CASE channel WHEN 'web' THEN 'new' ELSE 'duplicate' END,sha256,run_id,NULL
FROM batches CROSS JOIN runs WHERE reason='auto';
INSERT INTO batch_items VALUES
    ('10000000-0000-0000-0000-000000000001',1,'Без имени','rejected',NULL,NULL,'invalid_name');
INSERT INTO watch_entries SELECT name,'watch-1',batch_id,sha256,'2026-01-03T03:04:06Z'
FROM batch_items WHERE status='duplicate';
INSERT INTO jobs SELECT run_id,2,now()+interval '30 seconds' FROM runs WHERE status='running';
INSERT INTO jobs SELECT run_id,0,now() FROM runs WHERE status='queued';
INSERT INTO logins VALUES ('expired-session',now()+interval '1 hour');
