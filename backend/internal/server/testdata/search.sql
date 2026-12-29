INSERT INTO files(sha256,sha1,md5,size,name,format,mime,header,parse_status)
VALUES(repeat('a',64),repeat('b',40),repeat('c',32),3,'Конфигурация.txt','UTF-8','text/plain','{"magic":[false,""]}','ok');
INSERT INTO batches(batch_id,actor_id,actor_login,channel,created_at)
SELECT gen_random_uuid(),id,login,CASE role WHEN 'watcher' THEN 'watcher' ELSE 'web' END,
CASE role WHEN 'watcher' THEN '2026-01-03T00:00:00Z' ELSE '2026-01-02T00:00:00Z' END::timestamptz FROM users WHERE role IN ('watcher','legacy_unknown');
INSERT INTO runs(run_id,sha256,reason,status,version,snapshot,trace,requested_by)
SELECT gen_random_uuid(),sha256,'auto','succeeded','demo','{}','[]',id FROM files CROSS JOIN users WHERE role='watcher';
INSERT INTO batch_items(batch_id,position,name,status,sha256,run_id)
SELECT batch_id,0,actor_login||'.txt',CASE channel WHEN 'watcher' THEN 'duplicate' ELSE 'new' END,sha256,run_id FROM batches CROSS JOIN runs;
INSERT INTO executions(id,preview,actor,sha256,version,snapshot)
SELECT run_id,false,requested_by,sha256,version,'{"root":{"nodes":[{"id":"read","name":"Read config"}]}}' FROM runs;
INSERT INTO artifacts(run_id,ordinal,depth,label,emit,sha256,sha1,md5,size,format,header)
SELECT run_id,0,0,'input',true,sha256,sha1,md5,size,format,header FROM runs JOIN files USING(sha256);
INSERT INTO steps(run_id,seq,start_id,node_id,kind,instance_path,artifact_id,in_edge_id,ordinal,status,module_id,module_name,module_version,finished_at,context_bytes)
SELECT run_id,n,'start'||n,'read','Action','{}',artifact_id,'next',0,'succeeded','demo','Demo',1,now(),0 FROM artifacts CROSS JOIN generate_series(1,2) n;
INSERT INTO action_results(activation_id,run_id,seq,node_id,artifact_id,module_id,module_version,module_name,kind,value)
SELECT activation_id,run_id,seq,node_id,artifact_id,module_id,module_version,module_name,
CASE seq WHEN 1 THEN 'json' ELSE 'text' END,
CASE seq WHEN 1 THEN '{"nested":[{"config":"demo-config-1701","password":"ignore-me"},false,3,""]}' ELSE '"longer demo-config-1701 text"' END::jsonb FROM steps;

-- Equal bytes, separate appearances in the execution.
INSERT INTO artifacts(run_id,parent_artifact_id,ordinal,depth,label,emit,sha256,sha1,md5,size,format,header)
SELECT run_id,artifact_id,n,1,'part',true,repeat('e',64),sha1,md5,size,format,header
FROM artifacts CROSS JOIN generate_series(1,2) n WHERE depth=0;
INSERT INTO steps(run_id,seq,start_id,node_id,kind,instance_path,artifact_id,in_edge_id,ordinal,status,module_id,module_name,module_version,finished_at,context_bytes,port,output)
SELECT run_id,2+ordinal,'scan'||ordinal,'check','YaraCondition','{}',artifact_id,'next',ordinal,'succeeded','','',NULL,now(),0,'Match',
 '{"matches":[{"rules":["DemoMatch"]}]}'
FROM artifacts WHERE depth=1;
