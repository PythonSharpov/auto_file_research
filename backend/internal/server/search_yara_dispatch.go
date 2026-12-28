package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/PythonSharpov/auto_file_research/backend/internal/ingest"
	"github.com/PythonSharpov/auto_file_research/backend/internal/queue"
)

func (a *API) dispatchSearch(w http.ResponseWriter, r *http.Request, out executor.Output) {
	ctx := r.Context()
	attempt, err := strconv.Atoi(r.Header.Get("X-Attempt"))
	if err != nil || attempt < 1 {
		w.WriteHeader(400)
		return
	}
	claim := queue.Claim{JobID: r.Header.Get("X-Job"), WorkerID: r.Header.Get("X-Ticket"), Attempt: attempt, Kind: "yara_search"}
	meta, err := queue.SearchContact(ctx, a.pool, &claim)
	if err != nil {
		w.WriteHeader(409)
		return
	}
	switch r.URL.Path {
	case "/input":
		f, err := a.files.OpenVerified(meta.SHA256, meta.Size)
		if err != nil {
			var p *ingest.Problem
			if errors.As(err, &p) && p.Code == "missing_original" {
				w.WriteHeader(404)
			} else if errors.As(err, &p) && p.Code == "corrupt_original" {
				w.WriteHeader(422)
			} else {
				w.WriteHeader(503)
			}
			return
		}
		defer f.Close()
		w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
		_, _ = io.Copy(w, f)
		return
	case "/complete":
		if err = queue.CompleteSearch(ctx, a.pool, claim, out); err != nil {
			w.WriteHeader(409)
			return
		}
	}
	w.WriteHeader(204)
}
