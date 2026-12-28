// Package search materializes immutable archive events. The live write path
// and the upgrade job both project the same source rows, never raw samples.
package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const Version = 1

func Normalize(v string) string { return norm.NFC.String(cases.Fold().String(norm.NFC.String(v))) }

type field struct{ name, path, value string }
type document struct {
	sha     string
	at      time.Time
	details map[string]any
	fields  []field
}

func (d *document) add(name, value string) {
	if value != "" {
		d.fields = append(d.fields, field{name, name, value})
	}
}

// Only structured report fields are traversed. Do not copy executable
// sources, credentials, binary payloads, debug records or system digests.
func privateKey(k string) bool {
	key := strings.NewReplacer("_", "", "-", "", " ", "").Replace(Normalize(k))
	switch key {
	case "sha256", "sha1", "md5", "hash", "hashes", "source", "script", "python", "yara", "rulebody", "rulesource", "binary", "bytes", "base64", "blob", "debug", "logs", "stack", "trace", "traceback", "authorization", "cookie", "credentials", "privatekey":
		return true
	}
	for _, part := range []string{"password", "passwd", "token", "secret", "apikey", "accesskey"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

func (d *document) walk(name, path string, v any) {
	switch value := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for k := range value {
			if !privateKey(k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := path + "[" + strconv.Quote(k) + "]"
			d.fields = append(d.fields, field{name, p + "#key", k})
			d.walk(name, p, value[k])
		}
	case []any:
		for i, item := range value {
			d.walk(name, fmt.Sprintf("%s[%d]", path, i), item)
		}
	case nil:
		d.fields = append(d.fields, field{name, path, "null"})
	default:
		d.fields = append(d.fields, field{name, path, fmt.Sprint(value)})
	}
}

func (d *document) result(name string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return err
	}
	d.walk(name, name, value)
	return nil
}

func (d *document) save(ctx context.Context, tx pgx.Tx, key string) error {
	kind, _, _ := strings.Cut(key, "/")
	_, err := tx.Exec(ctx, `INSERT INTO search_documents(source_id,kind,sha256,occurred_at,details,normalization,field_count)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(source_id) DO UPDATE SET
 details=excluded.details, normalization=excluded.normalization,field_count=excluded.field_count,
 sha256=excluded.sha256,occurred_at=excluded.occurred_at`, key, kind, d.sha, d.at, d.details, Version, len(d.fields))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM search_fields WHERE source_id=$1", key); err != nil {
		return err
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"search_fields"}, []string{"source_id", "ordinal", "field", "path", "original", "normalized_text"},
		pgx.CopyFromSlice(len(d.fields), func(i int) ([]any, error) {
			f := d.fields[i]
			return []any{key, i, f.name, f.path, f.value, Normalize(f.value)}, nil
		}))
	return err
}

func IndexFile(ctx context.Context, tx pgx.Tx, sha string) error {
	d := document{sha: sha, details: map[string]any{}}
	var name, format, mime string
	var header []byte
	err := tx.QueryRow(ctx, "SELECT created_at,name,format,mime,header FROM files WHERE sha256=$1", sha).Scan(&d.at, &name, &format, &mime, &header)
	if err != nil {
		return err
	}
	d.add("name", name)
	d.add("format", format)
	d.add("mime", mime)
	if err = d.result("header", header); err != nil {
		return err
	}
	return d.save(ctx, tx, "files/"+sha)
}

func IndexUpload(ctx context.Context, tx pgx.Tx, batch string, position int) error {
	var d document
	var name, actor, login, channel, status string
	err := tx.QueryRow(ctx, `SELECT i.sha256,b.created_at,i.name,b.actor_id::text,b.actor_login,b.channel,i.status
 FROM batch_items i JOIN batches b USING(batch_id) WHERE batch_id=$1 AND position=$2`, batch, position).
		Scan(&d.sha, &d.at, &name, &actor, &login, &channel, &status)
	if err != nil {
		return err
	}
	d.details = map[string]any{"batch_id": batch, "position": position, "name": name, "actor_id": actor, "actor_login": login, "channel": channel, "status": status}
	d.add("name", name)
	d.add("actor_login", login)
	d.add("channel", channel)
	d.add("status", status)
	return d.save(ctx, tx, "uploads/"+batch+"/"+strconv.Itoa(position))
}

// Read just the label from the historical graph, following group calls.
// Current graph versions and library sources are never used as search text.
const stepSQL = `SELECT r.sha256,s.finished_at,jsonb_strip_nulls(jsonb_build_object(
 'activation_id',s.activation_id,'run_id',s.run_id,'artifact_id',s.artifact_id,
 'version',r.version,'graph_id',v.graph_id,'requested_by',r.requested_by,
 'node_id',s.node_id,'kind',s.kind,'port',s.port,'error_code',nullif(s.error_code,''),
 'module_id',nullif(s.module_id,''),'module_name',nullif(s.module_name,''),'module_version',s.module_version,
 'action',a.activation_id IS NOT NULL,'instance_path',s.instance_path)),
 CASE WHEN s.kind='Action' THEN a.value WHEN s.kind='PythonCondition' THEN s.output->'value' END,
 CASE WHEN s.kind='YaraCondition' THEN s.output->'matches' END,
 CASE WHEN $2::text<>'' THEN $2 ELSE (
 WITH RECURSIVE scope(doc,depth) AS (
   SELECT x.snapshot->'root',0
   UNION ALL SELECT x.snapshot->'groups'->(n->>'group_id'),depth+1 FROM scope,
     jsonb_array_elements(doc->'nodes') n WHERE depth<cardinality(s.instance_path) AND n->>'id'=s.instance_path[depth+1])
 SELECT n->>'name' FROM scope,jsonb_array_elements(doc->'nodes') n
 WHERE depth=cardinality(s.instance_path) AND n->>'id'=s.node_id LIMIT 1) END
 FROM steps s JOIN runs r USING(run_id) JOIN executions x ON x.id=s.run_id AND NOT x.preview
 LEFT JOIN graph_versions v ON v.id::text=r.version LEFT JOIN action_results a USING(activation_id)
 WHERE s.activation_id=$1`

func IndexStep(ctx context.Context, tx pgx.Tx, id, label string) error {
	var d document
	var result, matches []byte
	var name *string
	err := tx.QueryRow(ctx, stepSQL, id, label).Scan(&d.sha, &d.at, &d.details, &result, &matches, &name)
	if err != nil {
		return err
	}
	m := d.details
	if name != nil && *name != "" {
		m["node_name"] = *name
		d.add("node", *name)
	}
	for _, pair := range [][2]string{{"node", "node_id"}, {"kind", "kind"}, {"port", "port"}, {"error", "error_code"}, {"module", "module_name"}, {"version", "module_version"}} {
		if v := m[pair[1]]; v != nil {
			d.add(pair[0], fmt.Sprint(v))
		}
	}
	if err = d.result("result", result); err != nil {
		return err
	}
	if m["kind"] == "YaraCondition" {
		var groups []struct{ Rules []string }
		if len(matches) > 0 {
			if err = json.Unmarshal(matches, &groups); err != nil {
				return err
			}
		}
		var rules []string
		for _, g := range groups {
			rules = append(rules, g.Rules...)
		}
		outcome := "no_match"
		if m["error_code"] != nil {
			outcome = "error"
		} else if m["port"] == "Match" {
			outcome = "match"
		}
		d.scan("node", outcome, rules)
	}
	return d.save(ctx, tx, "nodes/"+id)
}

func (d *document) scan(kind, outcome string, rules []string) {
	d.details["scan_kind"] = kind
	d.details["outcome"] = outcome
	if rules == nil {
		rules = []string{}
	}
	d.details["rules"] = rules
	d.add("outcome", outcome)
	for i, r := range rules {
		d.fields = append(d.fields, field{"rule", fmt.Sprintf("rule[%d]", i), r})
	}
}

func IndexScan(ctx context.Context, tx pgx.Tx, id, sha string) error {
	d := document{sha: sha}
	var author, outcome, code string
	var rules []string
	err := tx.QueryRow(ctx, `SELECT checked_at,author_id::text,outcome,rules,error_code
 FROM search_results JOIN search_jobs USING(job_id) WHERE job_id=$1 AND sha256=$2`, id, sha).
		Scan(&d.at, &author, &outcome, &rules, &code)
	if err != nil {
		return err
	}
	d.details = map[string]any{"job_id": id, "author_id": author, "error_code": code}
	d.scan("archive", outcome, rules)
	d.add("error", code)
	return d.save(ctx, tx, "scans/"+id+"/"+sha)
}
