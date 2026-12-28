package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
	"github.com/jackc/pgx/v5"
)

type searchPage struct {
	Limit  *int   `json:"limit"`
	Cursor string `json:"cursor"`
}

func (p searchPage) size() int {
	if p.Limit == nil {
		return 25
	}
	return *p.Limit
}

type searchPosition struct {
	Score float32
	At    time.Time
	Key   string
}

type hashRequest struct {
	searchPage
	Hash      string `json:"hash"`
	Algorithm string `json:"algorithm"`
}

type searchRequest struct {
	searchPage
	Scope     string        `json:"scope"`
	Query     *string       `json:"query"`
	Mode      string        `json:"mode"`
	Field     string        `json:"field"`
	Threshold *float64      `json:"threshold"`
	Filters   searchFilters `json:"filters"`
}

type searchFilters struct {
	SHA         string     `json:"sha256"`
	Format      string     `json:"format"`
	Min         *int64     `json:"min_size"`
	Max         *int64     `json:"max_size"`
	Actor       string     `json:"actor_id"`
	Channel     string     `json:"channel"`
	Status      string     `json:"status"`
	From        *time.Time `json:"uploaded_from"`
	To          *time.Time `json:"uploaded_to"`
	Run         string     `json:"run_id"`
	Requester   string     `json:"requested_by"`
	Node        string     `json:"node_id"`
	Module      string     `json:"module_id"`
	Version     *int       `json:"module_version"`
	Outcome     string     `json:"outcome"`
	CheckedFrom *time.Time `json:"checked_from"`
	CheckedTo   *time.Time `json:"checked_to"`
	Author      string     `json:"author_id"`
}

var scopeFields = map[string][]string{
	"files":   {"name", "format", "mime", "header"},
	"uploads": {"name", "actor_login", "channel", "status"},
	"nodes":   {"kind", "node", "port", "rule", "result", "error", "module", "version", "outcome"},
	"actions": {"module", "version", "result"},
	"scans":   {"rule", "error", "outcome"},
}

func intervalOK(from, to *time.Time) bool {
	for _, v := range []*time.Time{from, to} {
		if v != nil {
			if _, offset := v.Zone(); offset != 0 {
				return false
			}
		}
	}
	return from == nil || to == nil || from.Before(*to)
}

func (f searchFilters) valid(scope string) bool {
	for _, id := range []string{f.Actor, f.Run, f.Requester, f.Author} {
		if id != "" && !validID(id) {
			return false
		}
	}
	if f.SHA != "" && !hashRE.MatchString(f.SHA) || f.Min != nil && *f.Min < 0 || f.Max != nil && *f.Max < 0 ||
		f.Min != nil && f.Max != nil && *f.Min > *f.Max || !intervalOK(f.From, f.To) || !intervalOK(f.CheckedFrom, f.CheckedTo) {
		return false
	}
	if !slices.Contains([]string{"", "web", "rest", "watcher"}, f.Channel) ||
		!slices.Contains([]string{"", "new", "duplicate"}, f.Status) ||
		!slices.Contains([]string{"", "match", "no_match", "error"}, f.Outcome) {
		return false
	}
	for _, v := range []string{f.Format, f.Module, f.Node} {
		if len(v) > 512 || strings.ContainsRune(v, 0) {
			return false
		}
	}
	step := f.Run != "" || f.Requester != "" || f.Node != ""
	if step && (scope == "files" || scope == "uploads" || f.Author != "") {
		return false
	}
	if (f.Module != "" || f.Version != nil) && scope != "nodes" && scope != "actions" || f.Version != nil && *f.Version < 1 {
		return false
	}
	return scope == "scans" || f.Author == "" && f.Outcome == "" && f.CheckedFrom == nil && f.CheckedTo == nil
}

func (q *searchRequest) validate() error {
	fields, ok := scopeFields[q.Scope]
	if !ok || !q.Filters.valid(q.Scope) || q.Field != "" && !slices.Contains(fields, q.Field) {
		return invalid
	}
	if q.Query == nil {
		if q.Filters == (searchFilters{}) || q.Mode != "" || q.Threshold != nil || q.Field != "" {
			return invalid
		}
		return nil
	}
	if strings.TrimSpace(*q.Query) == "" || utf8.RuneCountInString(*q.Query) > 512 || strings.ContainsRune(*q.Query, 0) {
		return invalid
	}
	switch q.Mode {
	case "exact", "literal":
		if q.Threshold != nil {
			return invalid
		}
	case "fuzzy":
		if q.Threshold == nil {
			v := 0.45
			q.Threshold = &v
		}
		if *q.Threshold < 0 || *q.Threshold > 1 {
			return invalid
		}
		n := 0
		for _, c := range *q.Query {
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				n++
			}
		}
		if n < 3 {
			return problem{422, "short_query", "Для нечёткого поиска нужны три буквы или цифры. Выберите режим «Подстрока»."}
		}
	default:
		return invalid
	}
	return nil
}

type searchSQL struct {
	args  []any
	where []string
}

func (b *searchSQL) arg(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}
func (b *searchSQL) and(expr string) { b.where = append(b.where, expr) }

func (b *searchSQL) filters(scope string, f searchFilters) {
	switch scope {
	case "actions":
		b.and("d.kind='nodes' AND d.details->>'action'='true'")
	case "scans":
		b.and("d.details ? 'scan_kind'")
	default:
		b.and("d.kind=" + b.arg(scope))
	}
	if f.SHA != "" {
		b.and("d.sha256=" + b.arg(f.SHA))
	}
	if f.Format != "" {
		b.and("f.format=" + b.arg(f.Format))
	}
	if f.Min != nil {
		b.and("f.size>=" + b.arg(*f.Min))
	}
	if f.Max != nil {
		b.and("f.size<=" + b.arg(*f.Max))
	}
	// All reception predicates belong to ONE joined event. In uploads the
	// document itself must be that event, down to its position in a batch.
	if f.Actor != "" || f.Channel != "" || f.Status != "" || f.From != nil || f.To != nil {
		cond := "i.sha256=d.sha256"
		if scope == "uploads" {
			cond += " AND b.batch_id=(d.details->>'batch_id')::uuid AND i.position=(d.details->>'position')::int"
		}
		if f.Actor != "" {
			cond += " AND b.actor_id=" + b.arg(f.Actor)
		}
		if f.Channel != "" {
			cond += " AND b.channel=" + b.arg(f.Channel)
		}
		if f.Status != "" {
			cond += " AND i.status=" + b.arg(f.Status)
		}
		if f.From != nil {
			cond += " AND b.created_at>=" + b.arg(*f.From)
		}
		if f.To != nil {
			cond += " AND b.created_at<" + b.arg(*f.To)
		}
		b.and("EXISTS(SELECT FROM batches b JOIN batch_items i USING(batch_id) WHERE " + cond + ")")
	}
	for _, pair := range [][2]string{{"run_id", f.Run}, {"requested_by", f.Requester}, {"node_id", f.Node}, {"module_id", f.Module}, {"outcome", f.Outcome}, {"author_id", f.Author}} {
		if pair[1] != "" {
			b.and("d.details->>'" + pair[0] + "'=" + b.arg(pair[1]))
		}
	}
	if f.Version != nil {
		b.and("d.details->>'module_version'=" + b.arg(strconv.Itoa(*f.Version)))
	}
	if f.CheckedFrom != nil {
		b.and("d.occurred_at>=" + b.arg(*f.CheckedFrom))
	}
	if f.CheckedTo != nil {
		b.and("d.occurred_at<" + b.arg(*f.CheckedTo))
	}
}

const fileJSON = `jsonb_build_object('name',f.name,'sha256',f.sha256,'sha1',f.sha1,'md5',f.md5,'size',f.size,'format',f.format)`

func (q searchRequest) statement(after searchPosition) (string, []any) {
	var b searchSQL
	match, rank, join := "'{}'::jsonb", "0::real", ""
	if q.Query != nil {
		term := search.Normalize(*q.Query)
		value := b.arg(term)
		score, predicate := "0::real", "normalized_text="+value
		start := "1"
		switch q.Mode {
		case "literal":
			escaped := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(term)
			predicate = `normalized_text LIKE ` + b.arg("%"+escaped+"%") + ` ESCAPE '\'`
			start = "greatest(1,strpos(normalized_text," + value + ")-80)"
		case "fuzzy":
			// Qualify pg_trgm objects for isolated schemas without public on search_path.
			score = "public.word_similarity(" + value + ",normalized_text)"
			predicate = value + " OPERATOR(public.<%) normalized_text AND " + score + ">" + b.arg(*q.Threshold) + "::double precision"
			match = "jsonb_build_object('score',m.score) || "
		}
		if q.Mode != "fuzzy" {
			match = ""
		}
		match += `jsonb_build_object('field',m.field,'path',left(m.path,512),'snippet',m.snippet)`
		if q.Field != "" {
			predicate += " AND field=" + b.arg(q.Field)
		} else {
			predicate += " AND field=ANY(" + b.arg(scopeFields[q.Scope]) + ")"
		}
		join = ` JOIN (SELECT DISTINCT ON (source_id) source_id,field,path,substring(original FROM ` + start + ` FOR 240) snippet,` + score + ` score
    FROM search_fields WHERE ` + predicate + `
    ORDER BY source_id,score DESC,path COLLATE "C",ordinal) m USING(source_id)`
		rank = "m.score"
	}
	b.filters(q.Scope, q.Filters)
	if after.Key != "" {
		b.and("(" + rank + ",d.occurred_at,d.source_id)<(" + b.arg(after.Score) + "::real," + b.arg(after.At) + "," + b.arg(after.Key) + ")")
	}
	sql := `SELECT ` + fileJSON + ` || (d.details-'action') || jsonb_build_object('source_id',d.source_id,'scope',` + b.arg(q.Scope) + `::text,'time',d.occurred_at)
 || ` + match + `,` + rank + ` AS score,d.occurred_at,d.source_id
 FROM search_documents d JOIN files f USING(sha256)` + join + " WHERE " + strings.Join(b.where, " AND ") +
		" ORDER BY score DESC,d.occurred_at DESC,d.source_id DESC LIMIT " + b.arg(q.size()+1)
	return sql, b.args
}

func (a *API) archiveSearch(hashes bool) endpoint {
	return func(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
		started := time.Now()
		if !a.searchLimiter.admitMax(p.User.ID, 120, 1200) {
			return response{}, tooMany
		}
		var page searchPage
		var params any
		var q searchRequest
		var h hashRequest
		if hashes {
			if err := readBody(r, &h); err != nil {
				return response{}, err
			}
			h.Hash = strings.TrimSpace(h.Hash)
			col := map[int]string{32: "md5", 40: "sha1", 64: "sha256"}[len(h.Hash)]
			algorithm := strings.ToLower(h.Algorithm)
			if algorithm == "sha-1" || algorithm == "sha-256" {
				algorithm = strings.Replace(algorithm, "-", "", 1)
			}
			if _, err := hex.DecodeString(h.Hash); err != nil || col == "" || algorithm != "" && algorithm != col {
				return response{}, invalid
			}
			h.Hash = strings.ToLower(h.Hash)
			h.Algorithm = col
			page = h.searchPage
			h.Cursor = ""
			params = h
		} else {
			if err := readBody(r, &q); err != nil {
				return response{}, err
			}
			if err := q.validate(); err != nil {
				return response{}, err
			}
			page = q.searchPage
			q.Cursor = ""
			params = q
		}
		n := page.size()
		if n < 1 || n > 100 {
			return response{}, invalid
		}
		var pos searchPosition
		if page.Cursor != "" && readSearchCursor(page.Cursor, params, &pos) != nil {
			return response{}, invalid
		}
		var sql string
		var args []any
		if hashes {
			sql = `SELECT ` + fileJSON + ` || jsonb_build_object('source_id','files/'||sha256,'scope','files','time',created_at),
    0::real,created_at,sha256 FROM files f WHERE f.` + h.Algorithm + `=$1 AND sha256>$2 ORDER BY sha256 LIMIT $3`
			args = []any{h.Hash, pos.Key, n + 1}
		} else {
			sql, args = q.statement(pos)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var building bool
		items := make([]json.RawMessage, 0, n)
		next := ""
		err := pgx.BeginTxFunc(ctx, a.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			if !hashes {
				if err := tx.QueryRow(ctx, "SELECT building OR normalization<>$1 FROM search_state", search.Version).Scan(&building); err != nil {
					return err
				}
			}
			if q.Threshold != nil {
				if _, err := tx.Exec(ctx, "SELECT set_config('pg_trgm.word_similarity_threshold',$1,true)", strconv.FormatFloat(*q.Threshold, 'f', -1, 64)); err != nil {
					return err
				}
			}
			rows, err := tx.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if len(items) == n {
					next = signSearchCursor(params, pos)
					break
				}
				var row json.RawMessage
				if err = rows.Scan(&row, &pos.Score, &pos.At, &pos.Key); err != nil {
					return err
				}
				items = append(items, row)
			}
			return rows.Err()
		})
		log.Printf("request_id=%s search_ms=%d count=%d", r.Header.Get("X-Request-ID"), time.Since(started).Milliseconds(), len(items))
		return ok(map[string]any{"items": items, "next_cursor": next, "building": building}), err
	}
}
