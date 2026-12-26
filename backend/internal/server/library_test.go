package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
)

func TestBuildAndVersions(t *testing.T) {
	db, c := setup(t)
	ctx := t.Context()
	admin := c.login(t, "admin")
	bad := admin.call(t, 422, "POST", "/environments", `{"name":"bad","python":"3.12","requirements":"# ok\n-r file"}`)
	if !strings.Contains(bad["message"].(string), "2") {
		t.Fatal(bad)
	}
	build := `{"name":"demo","python":"3.12","requirements":"six==1.17.0"}`
	env := admin.call(t, 202, "POST", "/environments", build)
	again := admin.call(t, 202, "POST", "/environments", build)
	if env["operation_id"] != again["operation_id"] {
		t.Fatal("build duplicated")
	}
	task, err := queue.AcquireOperation(ctx, db, "test")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	if err = queue.CompleteOperation(ctx, db, *task, "", nil, json.RawMessage(`{"image":"test-fixture"}`)); err != nil {
		t.Fatal(err)
	}
	// A failed build on the same entry must not replace the first image.
	next := admin.call(t, 202, "POST", "/environments", fmt.Sprintf(`{"entry_id":%q,"name":"demo","python":"3.13","requirements":"six==1.17.0"}`, env["entry_id"]))
	task, err = queue.AcquireOperation(ctx, db, "test")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	if err = queue.CompleteOperation(ctx, db, *task, "install_failed", nil, nil); err != nil {
		t.Fatal(err)
	}
	failed := admin.call(t, 200, "GET", "/environments/"+next["id"].(string), "")
	original := admin.call(t, 200, "GET", "/environments/"+env["id"].(string), "")
	if failed["status"] != "failed" || original["status"] != "ready" || original["manifest"].(map[string]any)["image"] != "test-fixture" {
		t.Fatal("failed build changed ready environment")
	}

	src := "def run(file_path, metadata, previous_results):\r\n    return True\r\n"
	create := fmt.Sprintf(`{"purpose":"condition","name":"demo","environment":%q,"source":%q}`, env["id"], src)
	first := admin.call(t, 201, "POST", "/modules", create, "Idempotency-Key", "v1")
	if again = admin.call(t, 201, "POST", "/modules", create, "Idempotency-Key", "v1"); again["id"] != first["id"] {
		t.Fatal("replay")
	}
	admin.call(t, 409, "POST", "/modules", create+" ", "Idempotency-Key", "v1")
	path := "/modules/" + first["id"].(string)
	admin.call(t, 409, "POST", path+"/publish", "")
	admin.call(t, 202, "POST", path+"/validate", "")
	task, err = queue.AcquireOperation(ctx, db, "test")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	if err = queue.CompleteOperation(ctx, db, *task, "", nil, json.RawMessage("true")); err != nil {
		t.Fatal(err)
	}
	admin.call(t, 200, "POST", path+"/publish", "")
	second := admin.call(t, 201, "POST", "/modules", fmt.Sprintf(`{"entry_id":%q,"purpose":"condition","name":"demo","source":"# draft"}`, first["entry_id"]))
	if second["id"] == first["id"] {
		t.Fatal("version overwritten")
	}
	if card := admin.call(t, 200, "GET", path, ""); card["source"] != src || card["published"] != true {
		t.Fatal(card)
	}
	if _, err = db.Exec(ctx, `UPDATE revisions SET source='bad'`); err == nil {
		t.Fatal("mutation allowed")
	}
	admin.call(t, 200, "POST", path+"/archive", "")
	if admin.call(t, 200, "GET", path, "")["archived"] != true {
		t.Fatal("archived reference lost")
	}
}
func TestRuleTrials(t *testing.T) {
	db, c := setup(t)
	ctx := t.Context()
	admin := c.login(t, "admin")
	for _, role := range []string{"editor", "analyst", "viewer"} {
		admin.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":%q,"role":%q,"password":%q}`, role, role, password))
	}
	editor := c.login(t, "editor")
	analyst := c.login(t, "analyst")
	viewer := c.login(t, "viewer")
	viewer.call(t, 403, "POST", "/trials", "{}")
	draft := editor.call(t, 201, "POST", "/modules", `{"name":"Private","purpose":"action","source":"# private source"}`)
	for _, other := range []client{editor, analyst, viewer} {
		other.call(t, 403, "POST", "/modules/"+draft["id"].(string)+"/publish", "")
		other.call(t, 403, "POST", "/runtimes", `{"name":"new","python":"3.13"}`)
	}
	viewer.call(t, 404, "GET", "/modules/"+draft["id"].(string), "")
	var leaked bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM audit_events a WHERE to_jsonb(a)::text LIKE '%private source%')`).Scan(&leaked); err != nil || leaked {
		t.Fatal("audit disclosed source", err)
	}
	analyst.call(t, 403, "POST", "/rules", "{}")
	editor.call(t, 403, "POST", "/environments", "{}")
	src := "rule demo {\r\n condition: true\r\n}\r\n"
	rule := editor.call(t, 201, "POST", "/rules", fmt.Sprintf(`{"name":"A","source":%q}`, src))
	path := "/rules/" + rule["id"].(string)
	if editor.call(t, 200, "GET", path, "")["source"] != src {
		t.Fatal("CRLF lost")
	}
	editor.call(t, 403, "POST", path+"/publish", "")
	analyst.call(t, 404, "GET", path, "")
	if len(analyst.call(t, 200, "GET", "/rules", "")["items"].([]any)) != 0 {
		t.Fatal("draft visible")
	}
	sha := digest("abc")
	_, err := db.Exec(ctx, `INSERT INTO files(sha256,sha1,md5,size,name,format,mime,header,parse_status)
 VALUES($1,'s','m',3,'test','UTF-8','text/plain','{}','ok')`, sha)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"kind":"yara","sha256":%q,"rules":[%q]}`, sha, rule["id"])
	analyst.call(t, 403, "POST", "/trials", body)
	trial := editor.call(t, 202, "POST", "/trials", body)
	url := "/trials/" + trial["operation_id"].(string)
	analyst.call(t, 404, "GET", url, "")
	admin.call(t, 200, "GET", url, "")
	editor.call(t, 200, "POST", url+"/cancel", "")
	if editor.call(t, 200, "GET", url, "")["status"] != "cancelled" {
		t.Fatal("not stopped")
	}
	var n int
	if err = db.QueryRow(ctx, "SELECT (SELECT count(*) FROM runs)+(SELECT count(*) FROM jobs)").Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
}
