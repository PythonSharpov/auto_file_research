package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
	"github.com/jackc/pgx/v5/pgxpool"
)

func searchFixture(t *testing.T) (*pgxpool.Pool, client) {
	t.Helper()
	db, c := setup(t)
	sql, err := os.ReadFile("testdata/search.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(t.Context(), string(sql)); err != nil {
		t.Fatal(err)
	}
	if err = search.Reindex(t.Context(), db, true); err != nil {
		t.Fatal(err)
	}
	return db, c.login(t, "admin")
}

func TestSearchS01S02(t *testing.T) {
	db, c := searchFixture(t)
	const path = "/search/hashes"
	for n, v := range map[int]string{32: "C", 40: "B", 64: "A"} {
		out := c.call(t, 200, "POST", path, fmt.Sprintf(`{"hash":"  %s  "}`, strings.Repeat(v, n)))
		if items := out["items"].([]any); len(items) != 1 || items[0].(map[string]any)["sha256"] != strings.Repeat("a", 64) {
			t.Fatal(out)
		}
	}
	for _, raw := range []string{`{"hash":"abcd"}`, `{"hash":"` + strings.Repeat("g", 32) + `"}`, `{"hash":"` + strings.Repeat("a", 64) + `","algorithm":"sha1"}`, `{"hash":"` + strings.Repeat("a", 64) + `","mode":"fuzzy"}`} {
		c.call(t, 422, "POST", path, raw)
	}
	if len(c.call(t, 200, "POST", path, `{"hash":"`+strings.Repeat("0", 64)+`"}`)["items"].([]any)) != 0 {
		t.Fatal("unknown hash")
	}
	if _, err := db.Exec(t.Context(), `INSERT INTO files SELECT repeat('d',64),sha1,md5,size,name,format,mime,header,parse_status,warning,created_at FROM files`); err != nil {
		t.Fatal(err)
	}
	cursor := ""
	for _, want := range []string{"a", "d"} {
		out := c.call(t, 200, "POST", path, fmt.Sprintf(`{"hash":"%s","cursor":%q,"limit":1}`, strings.Repeat("c", 32), cursor))
		if items := out["items"].([]any); len(items) != 1 || items[0].(map[string]any)["sha256"] != strings.Repeat(want, 64) {
			t.Fatal(out)
		}
		cursor = out["next_cursor"].(string)
	}
	if cursor != "" {
		t.Fatal("extra page")
	}
}

func (c client) hits(t *testing.T, body string, n int) []any {
	t.Helper()
	page := c.call(t, 200, "POST", "/search/query", body)
	items := page["items"].([]any)
	if len(items) != n || page["building"] != false {
		t.Fatalf("expected %d, got %v", n, page)
	}
	return items
}

func TestSearchS03S04(t *testing.T) {
	_, c := searchFixture(t)
	const day = `"uploaded_from":"2026-01-02T00:00:00Z","uploaded_to":"2026-01-03T00:00:00Z"`
	const watcher = `"actor_id":"00000000-0000-0000-0000-000000000001"`
	c.hits(t, `{"scope":"files","filters":{"format":"UTF-8"}}`, 1)
	c.hits(t, `{"scope":"uploads","filters":{"min_size":0}}`, 2)
	for _, scope := range []string{"uploads", "files", "nodes"} {
		c.hits(t, `{"scope":"`+scope+`","filters":{`+day+","+watcher+`}}`, 0)
	}
	old := c.hits(t, `{"scope":"uploads","filters":{`+day+`}}`, 1)[0].(map[string]any)
	recent := c.hits(t, `{"scope":"uploads","filters":{"status":"duplicate","channel":"watcher",`+watcher+`}}`, 1)[0].(map[string]any)
	if old["actor_login"] != "legacy_unknown" || recent["actor_login"] != "watcher" || old["batch_id"] == recent["batch_id"] {
		t.Fatal(old, recent)
	}
	c.hits(t, `{"scope":"actions","filters":{"uploaded_from":"2026-01-02T00:00:00Z","module_version":1}}`, 2)
}

func TestSearchS06S07S09(t *testing.T) {
	_, c := searchFixture(t)
	exact := c.hits(t, `{"scope":"actions","query":"demo-config-1701","mode":"exact"}`, 1)[0].(map[string]any)
	if exact["path"] != `result["nested"][0]["config"]` || exact["node_name"] != "Read config" {
		t.Fatal(exact)
	}
	c.hits(t, `{"scope":"actions","query":"DEMO-CONFIG-1701","mode":"literal","field":"result"}`, 2)
	c.hits(t, `{"scope":"actions","query":"demo-confg-1701","mode":"exact"}`, 0)
	c.hits(t, `{"scope":"actions","query":"ignore-me","mode":"literal"}`, 0)
	c.hits(t, `{"scope":"actions","query":"demo-confg-1701","mode":"fuzzy"}`, 2)
	c.hits(t, `{"scope":"files","query":"Конфигурция","mode":"fuzzy"}`, 1)
	c.hits(t, `{"scope":"files","query":"Конфигурция","mode":"exact"}`, 0)
	c.hits(t, `{"scope":"files","query":"%_","mode":"literal"}`, 0)
	hits := c.hits(t, `{"scope":"scans","query":"demomatch","mode":"exact","filters":{"outcome":"match"}}`, 2)
	a, b := hits[0].(map[string]any), hits[1].(map[string]any)
	if a["activation_id"] == b["activation_id"] || a["artifact_id"] == b["artifact_id"] || a["run_id"] != b["run_id"] || a["scan_kind"] != "node" {
		t.Fatal(hits)
	}
}

func TestSearchS08(t *testing.T) {
	_, c := searchFixture(t)
	const path = "/search/query"
	const base = `{"scope":"scans","query":"DemoMatch","mode":"fuzzy","limit":1`
	first := c.call(t, 200, "POST", path, base+"}")
	cur := first["next_cursor"].(string)
	if cur == "" {
		t.Fatal(first)
	}
	next := fmt.Sprintf(`,"cursor":%q}`, cur)
	second := c.call(t, 200, "POST", path, base+next)
	if second["next_cursor"] != "" || first["items"].([]any)[0].(map[string]any)["source_id"] == second["items"].([]any)[0].(map[string]any)["source_id"] {
		t.Fatal(first, second)
	}
	for _, bad := range []string{base + `,"threshold":0.2` + next, base + `,"filters":{"outcome":"match"}` + next, base + strings.Replace(next, cur, "x"+cur, 1), `{"scope":"files","query":"ab","mode":"fuzzy"}`, `{"scope":"files","query":" ","mode":"exact"}`, `{"scope":"files","filters":{"outcome":"match"}}`, `{"scope":"files","query":"file","field":"rule","mode":"exact"}`} {
		c.call(t, 422, "POST", path, bad)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			threshold := i % 2
			w := c.send("POST", path, base+fmt.Sprintf(`,"threshold":%d}`, threshold))
			var res struct{ Items []json.RawMessage }
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil || len(res.Items) != 1-threshold {
				t.Error(w.Code, w.Body)
			}
		})
	}
	wg.Wait()
}
