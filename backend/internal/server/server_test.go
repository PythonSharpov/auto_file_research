package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

const origin = "http://127.0.0.1:8080"
const password = "example-pass-for-test"

type client struct {
	http.Handler
	cookie *http.Cookie
	csrf   string
}

func setup(t *testing.T) (*pgxpool.Pool, client) {
	t.Helper()
	db := testdb.New(t)
	if err := Bootstrap(t.Context(), db, password, false); err != nil {
		t.Fatal(err)
	}
	cfg := ingest.Config{Store: t.TempDir(), Inbox: t.TempDir(), MaxFileBytes: 1024, MaxBatchBytes: 2048, MaxFiles: 8}
	return db, client{Handler: New(db, cfg, origin, nil)}
}

func (c client) send(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, prefix+path, strings.NewReader(body))
	r.Header.Set("Origin", origin)
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	r.Header.Set("X-CSRF-Token", c.csrf)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	return w
}
func (c client) call(t *testing.T, status int, method, path, body string, headers ...string) map[string]any {
	t.Helper()
	w := c.send(method, path, body, headers...)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d, %s", method, path, w.Code, status, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing response headers")
	}
	if status == 204 {
		return nil
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if status >= 400 && (result["code"] == nil || result["message"] == nil || result["request_id"] != w.Header().Get("X-Request-ID")) {
		t.Fatal("error envelope")
	}
	return result
}
func (c client) login(t *testing.T, name string) client {
	t.Helper()
	w := c.send("POST", "/auth/login", fmt.Sprintf(`{"login":%q,"password":%q}`, name, password))
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	var p principal
	if json.Unmarshal(w.Body.Bytes(), &p) != nil || p.User.Login != name || p.CSRF == "" {
		t.Fatal("invalid principal")
	}
	c.cookie = w.Result().Cookies()[0]
	if !c.cookie.HttpOnly || c.cookie.SameSite != http.SameSiteStrictMode || c.cookie.Path != prefix {
		t.Fatal("cookie flags")
	}
	c.csrf = p.CSRF
	return c
}

func TestOpenAPI(t *testing.T) {
	file := os.Getenv("AFR_OPENAPI")
	if file == "" {
		file = "../../../docs/contracts/openapi.json"
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	if err = json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	h := New(nil, ingest.Config{}, origin, data)
	routes := 0
	for path, methods := range spec.Paths {
		for method := range methods {
			r := httptest.NewRequest(strings.ToUpper(method), path, nil)
			w := httptest.NewRecorder()
			if path == "/health/ready" {
				continue
			}
			if path == prefix+"/auth/login" {
				r.Header.Set("Origin", origin)
			}
			h.ServeHTTP(w, r)
			if w.Code == 404 || w.Code == 405 {
				t.Errorf("missing route %s %s", method, path)
			}
			routes++
		}
	}
	if routes < 20 {
		t.Fatal("missing OpenAPI operations")
	}
}

func TestSessionAndRoleChanges(t *testing.T) {
	db, c := setup(t)
	admin := c.login(t, "admin")
	c.call(t, 401, "GET", "/files", "")
	c.call(t, 403, "POST", "/auth/login", "{}", "Origin", "https://example.invalid")
	c.call(t, 401, "POST", "/auth/login", `{"login":"admin","password":"wrong"}`)
	c.call(t, 413, "POST", "/auth/login", strings.Repeat("x", 8193))
	admin.call(t, 401, "GET", "/files", "", "Authorization", "Bearer obsolete")
	admin.call(t, 403, "POST", "/auth/logout", "", "Origin", "https://example.invalid")
	admin.call(t, 403, "POST", "/auth/logout", "", "X-CSRF-Token", "")
	admin.call(t, 422, "POST", "/users", `{"login":"short","password":"x","role":"editor"}`)
	admin.call(t, 422, "POST", "/users", `{"login":"watcher","password":"lengthy-password","role":"admin"}`)
	adminID := admin.call(t, 200, "GET", "/auth/session", "")["user"].(map[string]any)["id"].(string)
	admin.call(t, 409, "PATCH", "/users/"+adminID, `{"enabled":false}`)
	for _, role := range []string{"viewer", "analyst", "editor"} {
		body := fmt.Sprintf(`{"login":"test-%s","password":%q,"role":"%s"}`, role, password, role)
		id := admin.call(t, 201, "POST", "/users", body)["id"].(string)
		admin.call(t, 409, "POST", "/users", body)
		u := c.login(t, "test-"+role)
		u.call(t, 200, "GET", "/files", "")
		u.call(t, 403, "GET", "/users", "")
		u.call(t, 403, "PATCH", "/users/"+id, `{"role":"admin"}`)
		want := 422 // allowed to reach multipart validation
		if role == "viewer" {
			want = 403
		}
		u.call(t, want, "POST", "/files", "")
		key := u.call(t, 201, "POST", "/keys", `{"label":"test","days":1}`)
		token := key["token"].(string)
		c.call(t, 200, "GET", "/files", "", "Authorization", "Bearer "+token)
		c.call(t, 401, "POST", "/keys", "{}", "Authorization", "Bearer "+token)
		admin.call(t, 404, "DELETE", "/keys/"+key["key"].(map[string]any)["id"].(string), "")
		admin.call(t, 200, "PATCH", "/users/"+id, `{"role":"viewer"}`)
		c.call(t, 403, "POST", "/files", "", "Authorization", "Bearer "+token)
		admin.call(t, 200, "PATCH", "/users/"+id, `{"enabled":false}`)
		c.call(t, 401, "GET", "/files", "", "Authorization", "Bearer "+token)
		u.call(t, 401, "GET", "/auth/session", "")
	}
	admin.call(t, 204, "POST", "/auth/logout", "")
	admin.call(t, 401, "GET", "/auth/session", "")
	var count int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM audit_events WHERE action='create_user'").Scan(&count); err != nil || count != 3 {
		t.Fatal(err, count)
	}
	if err := Bootstrap(t.Context(), db, password, false); err == nil {
		t.Fatal("duplicate bootstrap")
	}
}

func TestConcurrentAdminDemotions(t *testing.T) {
	db, c := setup(t)
	admin := c.login(t, "admin")
	adminID := admin.call(t, 200, "GET", "/auth/session", "")["user"].(map[string]any)["id"].(string)
	id := admin.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":"second","role":"admin","password":%q}`, password))["id"].(string)
	other := c.login(t, "second")
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for uid, u := range map[string]client{adminID: admin, id: other} {
		wg.Go(func() { codes <- u.send("PATCH", "/users/"+uid, `{"role":"viewer"}`).Code })
	}
	wg.Wait()
	if (<-codes)+(<-codes) != 609 {
		t.Fatal("expected 200 and 409")
	}
	if err := RequireAdmin(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := Bootstrap(t.Context(), db, "replacement-example", true); err != nil {
		t.Fatal(err)
	}
	admin.call(t, 401, "GET", "/auth/session", "")
}

func TestRateAndExpiration(t *testing.T) {
	var l attempts
	for i := 0; i < 10; i++ {
		if !l.admit("login") {
			t.Fatal(i)
		}
	}
	if l.admit("login") {
		t.Fatal("unlimited logins")
	}
	l.until = time.Now().Add(-time.Minute)
	if !l.admit("login") {
		t.Fatal("limit did not recover")
	}
	db, c := setup(t)
	u := c.login(t, "admin")
	token := u.call(t, 201, "POST", "/keys", `{"label":"test","days":2}`)["token"].(string)
	_, err := db.Exec(t.Context(), `UPDATE sessions SET expires_at=now(); UPDATE api_keys SET expires_at=now()`)
	if err != nil {
		t.Fatal(err)
	}
	u.call(t, 401, "GET", "/auth/session", "")
	c.call(t, 401, "GET", "/files", "", "Authorization", "Bearer "+token)
}
func TestArchiveCursors(t *testing.T) {
	_, c := setup(t)
	u := c.login(t, "admin")
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for i, data := range []string{"abc", "xyz", "abc"} {
		part, err := writer.CreateFormFile("files", fmt.Sprintf("name%d.bin", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"Content-Type", writer.FormDataContentType(), "Idempotency-Key", "req1"}
	batch := u.call(t, 202, "POST", "/files", body.String(), args...)
	id := batch["batch_id"].(string)
	u.call(t, 200, "GET", "/batches/"+id, "")
	if u.call(t, 202, "POST", "/files", body.String(), args...)["batch_id"] != id {
		t.Fatal("replay")
	}
	item := batch["items"].([]any)[0].(map[string]any)
	file := "/files/" + item["sha256"].(string)
	u.call(t, 200, "GET", file, "")
	u.call(t, 200, "GET", "/runs/"+item["run_id"].(string), "")
	u.call(t, 422, "POST", file+"/reanalyze", "")
	u.call(t, 202, "POST", file+"/reanalyze", "", "Idempotency-Key", "req1")
	for _, path := range []string{"/files", file + "/runs", file + "/uploads"} {
		first := u.call(t, 200, "GET", path+"?limit=1", "")
		cur := first["next_cursor"].(string)
		second := u.call(t, 200, "GET", path+"?limit=1&cursor="+cur, "")
		if len(second["items"].([]any)) != 1 || second["next_cursor"] != nil {
			t.Fatal("last page")
		}
		u.call(t, 422, "GET", path+"?cursor=bad", "")
		u.call(t, 422, "GET", path+"?limit=101", "")
	}
	state := u.call(t, 200, "GET", "/status", "")
	if state["queue"].(map[string]any)["queued"] != float64(3) {
		t.Fatal(state)
	}
}

func TestRoleChangeDuringOperation(t *testing.T) {
	db, c := setup(t)
	admin := c.login(t, "admin")
	id := admin.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":"temporary","role":"admin","password":%q}`, password))["id"].(string)
	other := c.login(t, "temporary")
	api := API{pool: db, origins: map[string]bool{origin: true}}
	r := httptest.NewRequest("POST", prefix+"/users", strings.NewReader(fmt.Sprintf(`{"login":"late","role":"admin","password":%q}`, password)))
	r.AddCookie(other.cookie)
	r.Header.Set("Origin", origin)
	r.Header.Set("X-CSRF-Token", other.csrf)
	p, err := api.authorize(r, false)
	if err != nil {
		t.Fatal(err)
	}
	admin.call(t, 200, "PATCH", "/users/"+id, `{"role":"viewer"}`)
	if _, err = api.createUser(httptest.NewRecorder(), r, p); err != denied {
		t.Fatal("stale authorization", err)
	}
}

func TestReadinessRequiresLiveWorkerAndWatcher(t *testing.T) {
	db, c := setup(t)
	probe := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		c.ServeHTTP(w, httptest.NewRequest("GET", "/health/ready", nil))
		if w.Code != want {
			t.Fatalf("readiness %d, want %d", w.Code, want)
		}
	}
	probe(503)
	if _, err := db.Exec(t.Context(), `INSERT INTO heartbeats(service,detail) VALUES ('worker:1','{}'),('worker:2','{}'),('watcher','{"pending":1}')`); err != nil {
		t.Fatal(err)
	}
	probe(200)
	status := c.login(t, "admin").call(t, 200, "GET", "/status", "")
	if status["queue"].(map[string]any)["workers"] != float64(2) {
		t.Fatal(status)
	}
	if _, err := db.Exec(t.Context(), `UPDATE heartbeats SET last_seen=now()-interval '2 minutes' WHERE service='watcher'`); err != nil {
		t.Fatal(err)
	}
	probe(503)
}

func TestAdminKeyAndAccountPolicy(t *testing.T) {
	db, c := setup(t)
	admin := c.login(t, "admin")
	token := admin.call(t, 201, "POST", "/keys", `{"label":"admin-test","days":1}`)["token"].(string)
	auth := []string{"Authorization", "Bearer " + token}
	other := c.call(t, 201, "POST", "/users", fmt.Sprintf(`{"login":"by-api","role":"editor","password":%q}`, password), auth...)
	c.call(t, 200, "PATCH", "/users/"+other["id"].(string), `{"enabled":false}`, auth...)
	c.call(t, 401, "POST", "/auth/login", fmt.Sprintf(`{"login":"by-api","password":%q}`, password))
	c.call(t, 403, "POST", "/files", "", append(auth, "Origin", "https://example.invalid")...)
	var rows int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE action='disable_user' AND target=$1`, other["id"]).Scan(&rows); err != nil || rows != 1 {
		t.Fatal(rows, err)
	}
	admin.call(t, 204, "POST", "/auth/password", fmt.Sprintf(`{"current_password":%q,"new_password":"changed-example-pass"}`, password))
	c.call(t, 401, "GET", "/users", "", auth...)
	admin.call(t, 401, "GET", "/auth/session", "")
}
