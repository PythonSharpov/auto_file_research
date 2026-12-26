package server

import (
	"encoding/json"
	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDispatchFencing(t *testing.T) {
	db, _ := setup(t)
	ctx := t.Context()
	secret := strings.Repeat("x", 40)
	handler := Dispatcher(db, ingest.Config{}, secret)
	_, err := db.Exec(ctx, `WITH op AS (INSERT INTO operations(kind,actor,required_role,request)
 SELECT 'trial',id,'admin','{}' FROM users WHERE login='admin' RETURNING id)
 INSERT INTO jobs(kind,task_key,attempt) SELECT 'trial',id::text,0 FROM op`)
	if err != nil {
		t.Fatal(err)
	}
	send := func(path, token, attempt, body string, want int) executor.Assignment {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		parts := strings.Split(token, "/")
		if len(parts) == 2 {
			r.Header.Set("X-Job", parts[0])
			r.Header.Set("X-Ticket", parts[1])
			r.Header.Set("X-Attempt", attempt)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d expected %d", path, w.Code, want)
		}
		var task executor.Assignment
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil {
				t.Fatal(err)
			}
		}
		return task
	}
	{
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/next", nil))
		if w.Code != 403 {
			t.Fatal("missing dispatcher credential")
		}
	}
	send("/next", "", "", "", 204)
	var expired string
	for i := 1; i <= 2; i++ {
		if _, err = queue.AcquireOperation(ctx, db, "worker"); err != nil {
			t.Fatal(err)
		}
		d := send("/next", "", "", "", 200)
		send("/next", "", "", "", 204)
		token := d.Job + "/" + d.Token
		if i == 1 {
			if _, err = db.Exec(ctx, "UPDATE jobs SET lease_until=now()"); err != nil {
				t.Fatal(err)
			}
			expired = token
			send("/pulse", token, "1", "", 409)
			continue
		}
		send("/pulse", token, "1", "", 409)
		send("/pulse", token, "2", "", 204)
		body := `{"schema":"Executor/v1","attempt":2,"duration_ms":42,"payload":true}`
		send("/complete", expired, "2", body, 409)
		send("/complete", expired, "1", strings.Replace(body, "attempt\":2", "attempt\":1", 1), 409)
		send("/complete", token, "2", body, 204)
		send("/complete", token, "2", body, 409)
	}
}
