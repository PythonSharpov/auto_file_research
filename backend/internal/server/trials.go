package server

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func resolve(ctx context.Context, tx pgx.Tx, p principal, id string, in *executor.Input) (bool, error) {
	if !validID(id) {
		return false, invalid
	}
	var purpose, src, image string
	var published bool
	var routes []string
	err := tx.QueryRow(ctx, `SELECT r.purpose,r.source,r.routes,s.published_at IS NOT NULL,coalesce(e.manifest->>'image','')
 FROM revisions r JOIN revision_state s ON s.revision=r.id JOIN library l ON l.id=r.entry
 LEFT JOIN revision_state e ON e.revision=r.environment AND e.status='ready'
 WHERE r.id=$1 AND NOT l.archived AND l.category IN ('rules','modules')`, id).Scan(&purpose, &src, &routes, &published, &image)
	if err != nil {
		return false, err
	}
	if !published && !p.can("editor") {
		return false, denied
	}
	if strings.TrimSpace(src) == "" || purpose != "yara" && image == "" {
		return false, problem{422, "incomplete", "Нужны исходный код и готовое окружение для Python."}
	}
	if in.Kind != "" && in.Kind != purpose {
		return false, invalid
	}
	in.Kind = purpose
	if purpose == "yara" {
		if in.Policy == "" {
			in.Policy = "ANY"
		}
		in.Rules = append(in.Rules, executor.Rule{ID: id, Source: src})
	} else {
		in.Source = src
		in.Routes = routes
		in.Image = image
	}
	return published, nil
}

type trial struct {
	SHA      string              `json:"sha256"`
	Kind     string              `json:"kind"`
	Revision string              `json:"revision"`
	Rules    []string            `json:"rules"`
	Policy   string              `json:"policy"`
	Source   string              `json:"source"`
	Previous []executor.Previous `json:"previous_results"`
}

var sampleHash = regexp.MustCompile("^[0-9a-f]{64}$")

func startTrial(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, data []byte) (response, error) {
	var d trial
	if executor.Decode(data, &d) != nil || !sampleHash.MatchString(d.SHA) || len(d.Previous) > 100 {
		return response{}, invalid
	}
	in := executor.Input{Kind: d.Kind, Previous: d.Previous}
	if in.Previous == nil {
		in.Previous = []executor.Previous{}
	}
	for _, v := range in.Previous {
		if !executor.ValidValue(v.Kind, v.Value) || v.ModuleVersion < 1 || v.ModuleID == "" || v.NodeID == "" || v.ActivationID == "" || v.ArtifactID == "" || v.InstancePath == nil {
			return response{}, invalid
		}
	}
	role := "analyst"
	switch d.Kind {
	case "yara":
		if d.Revision != "" {
			d.Rules = append(d.Rules, d.Revision)
			d.Revision = ""
		}
		if d.Policy != "" && d.Policy != "ANY" && d.Policy != "ALL" || len(d.Rules) > 64 {
			return response{}, invalid
		}
		in.Policy = d.Policy
		if in.Policy == "" {
			in.Policy = "ANY"
		}
		if d.Source != "" {
			if !p.can("editor") {
				return response{}, denied
			}
			if len(d.Rules) > 0 || len(d.Source) > 262144 {
				return response{}, invalid
			}
			role = "editor"
			in.Rules = []executor.Rule{{ID: uuid.NewString(), Source: d.Source}}
		} else {
			if len(d.Rules) == 0 {
				return response{}, problem{422, "empty_rules", "Выберите хотя бы одно правило."}
			}
			seen := map[string]bool{}
			for _, id := range d.Rules {
				if seen[id] {
					return response{}, invalid
				}
				seen[id] = true
				published, err := resolve(ctx, tx, p, id, &in)
				if err != nil {
					return response{}, err
				}
				if !published {
					role = "editor"
				}
			}
		}
	case "condition", "action":
		published, err := resolve(ctx, tx, p, d.Revision, &in)
		if err != nil {
			return response{}, err
		}
		if !published {
			role = "editor"
		}
	case "zip", "zip_recursive":
		if d.Revision != "" {
			return response{}, invalid
		}
	default:
		return response{}, invalid
	}
	if d.Kind != "yara" && (d.Source != "" || len(d.Rules) > 0 || d.Policy != "") {
		return response{}, invalid
	}
	m := executor.Metadata{SHA256: d.SHA, Lineage: []json.RawMessage{}}
	err := tx.QueryRow(ctx, "SELECT sha1,md5,size,format,header FROM files WHERE sha256=$1", d.SHA).Scan(&m.SHA1, &m.MD5, &m.Size, &m.Format, &m.Header)
	if err != nil {
		return response{}, err
	}
	if m.Size > executor.MaxBytes {
		return response{}, problem{413, "input_limit", "Для пробы выберите образец до 64 МиБ."}
	}
	in.Metadata = &m
	op, err := enqueue(ctx, tx, p, r, "trial", role, d.Revision, in)
	return response{202, map[string]string{"operation_id": op}}, err
}
func (a *API) operation(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	id := r.PathValue("id")
	if !validID(id) {
		return response{}, missing
	}
	var data json.RawMessage
	var role string
	err := a.pool.QueryRow(r.Context(), `SELECT required_role,jsonb_build_object('id',id,'kind',kind,'revision',revision,
 'status',status,'result',result,'error_code',error_code,'expires_at',expires_at,'created_at',created_at)
 FROM operations WHERE id=$1 AND (actor=$2 OR $3) AND expires_at>now()`, id, p.User.ID, p.can("admin")).Scan(&role, &data)
	if err != nil {
		return response{}, err
	}
	if !p.can(role) {
		return response{}, denied
	}
	return ok(data), nil
}

func cancelOperation(ctx context.Context, tx pgx.Tx, p principal, r *http.Request, _ []byte) (response, error) {
	id := r.PathValue("id")
	var job, role string
	// Match the queue's lock order. Actor and required role are immutable;
	// the UPDATE below takes the operation lock after the job is fenced.
	err := tx.QueryRow(ctx, `SELECT j.job_id::text,o.required_role FROM operations o JOIN jobs j ON j.task_key=o.id::text AND j.kind=o.kind
 WHERE o.id=$1 AND (o.actor=$2 OR $3) FOR UPDATE OF j`, id, p.User.ID, p.can("admin")).Scan(&job, &role)
	if err != nil {
		return response{}, err
	}
	if !p.can(role) {
		return response{}, denied
	}
	if _, err = tx.Exec(ctx, `UPDATE operations SET status='cancelled',ticket=NULL,error_code='cancelled' WHERE id=$1`, id); err != nil {
		return response{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE revision_state SET status='failed',error_code='cancelled' WHERE revision=(SELECT revision FROM operations WHERE id=$1 AND kind<>'trial')`, id); err != nil {
		return response{}, err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM jobs WHERE job_id=$1", job); err != nil {
		return response{}, err
	}
	return ok(map[string]string{"operation_id": id}), logEvent(r, tx, p.User.ID, "runtime.cancel", id)
}
