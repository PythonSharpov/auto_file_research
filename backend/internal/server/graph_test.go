package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
)

func TestGraphCatalogAndPublication(t *testing.T) {
	db, c := setup(t)
	ctx := t.Context()
	admin := c.login(t, "admin")
	admin.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":"viewer","password":%q,"role":"viewer"}`, password))
	viewer := c.login(t, "viewer")
	rule := admin.call(t, 201, "POST", "/rules", `{"name":"Sample A","source":"rule a { condition: true }\r\n"}`)
	ruleID := rule["id"].(string)
	// Isolate library publication from Docker; the runner integration suite
	// independently executes real YARA on the resulting graph.
	admin.call(t, 202, "POST", "/rules/"+ruleID+"/validate", "")
	job, err := queue.AcquireOperation(ctx, db, "test")
	if err != nil || job == nil {
		t.Fatal(err)
	}
	if err = queue.CompleteOperation(ctx, db, *job, "", nil, json.RawMessage("true")); err != nil {
		t.Fatal(err)
	}
	admin.call(t, 200, "POST", "/rules/"+ruleID+"/publish", "")
	groupDoc := fmt.Sprintf(`{"name":"Named group","document":{
 "entry_id":"q","outputs":["done"],
 "nodes":[{"id":"q","kind":"YaraCondition","rule_ids":[%q],"policy":"ALL","area_id":"a"},
 {"id":"r","kind":"Return","port":"done"}],
 "areas":[{"id":"a","name":"Rules","width":120,"height":60}],
 "edges":[{"id":"m","from_id":"q","to_id":"r","port":"Match"},
 {"id":"d","from_id":"q","to_id":"r","port":"Default"},
 {"id":"f","from_id":"q","to_id":"r","port":"Error"}]}}`, ruleID)
	group := admin.call(t, 201, "POST", "/groups", groupDoc)
	gpath := "/groups/" + group["id"].(string)
	groupVersion := admin.call(t, 201, "POST", gpath+"/publish", `{"revision":1}`)["version_id"].(string)
	body := fmt.Sprintf(`{"name":"Graph","document":{
 "starts":[{"id":"start","active":true}],
 "nodes":[{"id":"start","kind":"Start"},{"id":"call","kind":"Group","group_id":%q},
 {"id":"end","kind":"End","outcome":"success"}],
 "edges":[{"id":"first","from_id":"start","to_id":"call","port":"Next"},
 {"id":"last","from_id":"call","to_id":"end","port":"done"}]}}`, groupVersion)
	create := admin.call(t, 201, "POST", "/graphs", body, "Idempotency-Key", "new")
	id := create["id"].(string)
	path := "/graphs/" + id
	viewer.call(t, 403, "GET", path+"/draft", "")
	viewer.call(t, 404, "GET", path, "")
	viewer.call(t, 403, "POST", path+"/publish", `{"revision":1}`)
	if got := admin.call(t, 201, "POST", "/graphs", body, "Idempotency-Key", "new"); got["id"] != id {
		t.Fatal("duplicate graph")
	}
	if v := admin.call(t, 200, "POST", path+"/validate", `{"revision":1}`); v["valid"] != true {
		t.Fatal(v)
	}
	v := admin.call(t, 201, "POST", path+"/publish", `{"revision":1,"group_depth":1}`)["version_id"].(string)
	ref := "?version_id=" + v
	if got := viewer.call(t, 200, "GET", "/graphs?limit=1&q=graph", ""); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	if got := viewer.call(t, 200, "GET", path+"/versions", ""); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	if got := viewer.call(t, 200, "GET", gpath+"/usage?version_id="+groupVersion, ""); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	if got := viewer.call(t, 200, "GET", path+"/dependencies"+ref, ""); got["library"].([]any)[0] != ruleID {
		t.Fatal(got)
	}
	if got := viewer.call(t, 200, "GET", path+"/find"+ref+"&q=condition", ""); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	if got := viewer.call(t, 200, "GET", path+"/children"+ref+"&instance_path=%5B%22call%22%5D&area_id=a", ""); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	viewer.call(t, 403, "GET", path+"/find?revision=1", "")
	vp := path + "/versions/" + v
	viewer.call(t, 403, "POST", vp+"/activate", `{"expected_version_id":""}`)
	viewer.call(t, 200, "GET", vp, "")
	admin.call(t, 200, "POST", vp+"/activate", `{"expected_version_id":""}`)
	if got := admin.call(t, 200, "GET", path, ""); got["active_version_id"] != v {
		t.Fatal(got)
	}
	if _, err = db.Exec(ctx, "UPDATE graph_versions SET revision=7"); err == nil {
		t.Fatal("publication was mutable")
	}
	admin.call(t, 200, "PUT", path+"/draft", fmt.Sprintf(`{"revision":1,"from_version_id":%q}`, v))
	if got := admin.call(t, 201, "POST", "/graphs", fmt.Sprintf(`{"name":"copy","from_version_id":%q}`, v)); got["id"] == id {
		t.Fatal(got)
	}
	viewer.call(t, 403, "POST", "/yara/paths", fmt.Sprintf(`{"graph_id":%q,"revision":2,"node_id":"end"}`, id))
	admin.call(t, 409, "POST", "/yara/paths", fmt.Sprintf(`{"graph_id":%q,"revision":1,"node_id":"end"}`, id))
	source := fmt.Sprintf(`{"version_id":%q,"node_id":"end","validate":true,"path":[
 {"edge_id":"last","instance_path":[]},{"edge_id":"d","instance_path":["call"]},{"edge_id":"first","instance_path":[]}]}`, v)
	got := viewer.call(t, 200, "POST", "/yara/assemble", source)
	if got["text"] != "rule a { condition: true }\r\n" || got["validation"] != "queued" {
		t.Fatal(got)
	}
	op := got["operation_id"].(string)
	if check := viewer.call(t, 200, "GET", "/yara/checks/"+op, ""); check["kind"] != "validate" {
		t.Fatal(check)
	}
	var count int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM operations WHERE id=$1 AND revision IS NULL AND sample IS NULL", op).Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
}
