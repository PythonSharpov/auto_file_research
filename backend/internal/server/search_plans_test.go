package server

import (
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
	"github.com/jackc/pgx/v5"
)

// Seed only the columns needed by the measured paths. No external files,
// production databases or planner overrides. Planner choices vary by locale.
func TestSearchPlans(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `
 WITH data AS (SELECT i,md5(i::text) h FROM generate_series(1,20000) i)
 INSERT INTO files(sha256,sha1,md5,size,name,format,mime,header,parse_status)
 SELECT h||h,h||left(h,8),h,i,CASE WHEN i=1701 THEN 'demo-config-1701' ELSE 'report-'||h END,
 'UTF-8','text/plain','{}','ok' FROM data;
 INSERT INTO batches(batch_id,actor_id,actor_login,channel,created_at)
 SELECT md5::uuid,id,login,'watcher','2025-01-01'::timestamptz+size*interval '1 second'
 FROM files CROSS JOIN users WHERE role='watcher';
 INSERT INTO batch_items(batch_id,position,name,status,sha256)
 SELECT md5::uuid,0,name,'new',sha256 FROM files;
 INSERT INTO search_documents(source_id,kind,sha256,occurred_at,details,normalization,field_count)
 SELECT 'files/'||sha256,'files',sha256,created_at,'{}',1,1 FROM files;
 INSERT INTO search_fields SELECT 'files/'||sha256,0,'name','name',name,name FROM files;
 ANALYZE files; ANALYZE batches; ANALYZE batch_items; ANALYZE search_documents; ANALYZE search_fields;`)
	if err != nil {
		t.Fatal(err)
	}
	// Include the normal GIN pending-list cleanup after the bulk import.
	if _, err = db.Exec(ctx, "VACUUM (ANALYZE) search_fields"); err != nil {
		t.Fatal(err)
	}
	var locale string
	if err = db.QueryRow(ctx, "SELECT datctype FROM pg_database WHERE datname=current_database()").Scan(&locale); err != nil {
		t.Fatal(err)
	}
	t.Log("20000 files, receptions and fields", locale)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT set_config('pg_trgm.word_similarity_threshold',$1,true)", "0.45"); err != nil {
		t.Fatal(err)
	}
	explain := func(sql string, args ...any) {
		rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			t.Log(line)
		}
	}
	explain("SELECT sha256 FROM files WHERE md5=md5('1701') ORDER BY sha256 LIMIT 26")
	explain(`SELECT i.sha256 FROM batches b JOIN batch_items i USING(batch_id)
 WHERE b.actor_id='00000000-0000-0000-0000-000000000001' AND b.created_at>='2025-01-01T00:28:21Z'
 AND b.created_at<'2025-01-01T00:28:22Z'`)
	term := "demo-confg-1701"
	q := searchRequest{Scope: "files", Query: &term, Mode: "fuzzy"}
	if err = q.validate(); err != nil {
		t.Fatal(err)
	}
	sql, args := q.statement(searchPosition{})
	explain(sql, args...)
}
