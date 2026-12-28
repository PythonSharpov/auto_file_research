package search

import (
	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
	"testing"
)

func TestProjection(t *testing.T) {
	var d document
	if err := d.result("result", []byte(`{"b":false,"a":["",42,{"имя":"Й"}],"password":"hidden","debug":{"x":"data"},"sha256":"digest"}`)); err != nil {
		t.Fatal(err)
	}
	if len(d.fields) != 7 || d.fields[1].value != "" || d.fields[2].value != "42" || d.fields[4].path != `result["a"][2]["имя"]` || Normalize(d.fields[4].value) != "й" || d.fields[6].value != "false" {
		t.Fatal(d.fields)
	}
}

func TestS05Resume(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	const seed = `INSERT INTO files(sha256,sha1,md5,size,name,format,mime,header,parse_status)
 SELECT repeat($1::text,64),repeat('1',40),repeat('2',32),3,$1,'demo','text/plain','{"x":[1,2]}','ok'`
	for _, name := range []string{"a", "b"} {
		if _, err := db.Exec(ctx, seed, name); err != nil {
			t.Fatal(err)
		}
	}
	done, err := Page(ctx, db, true, 1)
	if err != nil || done {
		t.Fatal(done, err)
	}
	var building bool
	if err = db.QueryRow(ctx, "SELECT building FROM search_state").Scan(&building); err != nil || !building {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, seed, "0"); err != nil {
		t.Fatal(err)
	}
	if err = IndexFile(ctx, tx, "0000000000000000000000000000000000000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = Reindex(ctx, db, true); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err = db.QueryRow(ctx, `SELECT NOT building AND (SELECT count(*) FROM search_documents)=3
 AND (SELECT count(*) FROM search_fields)=18 AND NOT EXISTS(SELECT FROM search_pending) FROM search_state`).Scan(&ok); err != nil || !ok {
			t.Fatal(err)
		}
	}
}
