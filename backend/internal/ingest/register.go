package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/PythonSharpov/auto_file_research/backend/internal/jobstore"
	"github.com/PythonSharpov/auto_file_research/backend/internal/search"
)

type Problem struct {
	Status        int
	Code, Message string
}

func (p *Problem) Error() string { return p.Code }

type Batch struct {
	BatchID string    `json:"batch_id"`
	Items   []Receipt `json:"items"`
}

type Receipt struct {
	Name      string  `json:"name"`
	Status    string  `json:"status"`
	SHA256    *string `json:"sha256"`
	RunID     *string `json:"run_id"`
	ErrorCode *string `json:"error_code"`
}

var (
	errConflictKey  = &Problem{409, "idempotency_conflict", "Этот ключ уже использован для другого запроса."}
	errLargeBatch   = &Problem{413, "batch_too_large", "Превышен размер запроса."}
	errMissingFiles = &Problem{422, "missing_files", "Добавьте файлы в поле files."}
	errMalformed    = &Problem{422, "invalid_multipart", "Проверьте структуру multipart."}
)

func streamProblem(err error) error {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return errLargeBatch
	}
	return errMalformed
}

// Upload consumes multipart directly. Parse the raw disposition because
// Part.FileName strips directory components before the application sees them.
func (s Service) Upload(r *http.Request, actorID, channel, key string) (Batch, error) {
	ctx := r.Context()
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" {
		return Batch{}, &Problem{422, "multipart_required", "Ожидался запрос multipart/form-data."}
	}
	if params["boundary"] == "" {
		return Batch{}, errMalformed
	}
	limit := s.Config.MaxBatchBytes + (1 << 20)
	if r.ContentLength > limit {
		return Batch{}, errLargeBatch
	}
	body := http.MaxBytesReader(nil, r.Body, limit)
	parts := multipart.NewReader(body, params["boundary"])
	var files []staged
	defer func() {
		for _, f := range files {
			f.discard()
		}
	}()
	remaining := s.Config.MaxBatchBytes
	signature := sha256.New()
	for {
		part, err := parts.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Batch{}, streamProblem(err)
		}
		if len(files) >= s.Config.MaxFiles {
			return Batch{}, &Problem{413, "too_many_files", "Превышено число файлов."}
		}
		disposition, p, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name, present := p["filename"]
		if err != nil || disposition != "form-data" || p["name"] != "files" || !present {
			return Batch{}, errMissingFiles
		}
		f, err := s.stage(ctx, io.LimitReader(part, remaining+1), name)
		if err != nil {
			return Batch{}, streamProblem(err)
		}
		files = append(files, f)
		remaining -= f.size
		if remaining < 0 {
			return Batch{}, errLargeBatch
		}
		if err := part.Close(); err != nil {
			return Batch{}, streamProblem(err)
		}
		// Frame the raw name and fixed-width digest, independent of multipart boundaries.
		signature.Write(binary.BigEndian.AppendUint64(nil, uint64(len(name))))
		signature.Write([]byte(name))
		signature.Write([]byte(f.digest))
	}
	if len(files) == 0 {
		return Batch{}, errMissingFiles
	}
	// Count the epilogue as well, even with chunked transfer encoding.
	if _, err := io.Copy(io.Discard, body); err != nil {
		return Batch{}, streamProblem(err)
	}
	var batch Batch
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		batch, err = s.register(ctx, tx, actorID, channel, key, hex.EncodeToString(signature.Sum(nil)), r.Header.Get("X-Request-ID"), files)
		return err
	})
	return batch, err
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func (s Service) Batch(ctx context.Context, id string) (Batch, error) {
	return getBatch(ctx, s.DB, id)
}

func getBatch(ctx context.Context, q querier, id string) (Batch, error) {
	rows, err := q.Query(ctx, `SELECT name,status,sha256,run_id::text,error_code FROM batch_items WHERE batch_id=$1 ORDER BY position`, id)
	if err != nil {
		return Batch{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Receipt])
	if err != nil {
		return Batch{}, err
	}
	if len(items) == 0 {
		return Batch{}, &Problem{404, "not_found", "Партия не найдена."}
	}
	return Batch{id, items}, nil
}

func lockKey(ctx context.Context, tx pgx.Tx, ns int, actorID, key string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1,hashtext($2))", ns, actorID+":"+key)
	return err
}

func audit(ctx context.Context, tx pgx.Tx, actorID, requestID, action, target, outcome string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_events(actor_id,request_id,action,target,outcome) VALUES ($1,$2,$3,$4,$5)`,
		actorID, requestID, action, target, outcome)
	return err
}

func (s Service) register(ctx context.Context, tx pgx.Tx, actorID, channel, key, fingerprint, requestID string, files []staged) (Batch, error) {
	if key != "" {
		if err := lockKey(ctx, tx, 2, actorID, key); err != nil {
			return Batch{}, err
		}
		var existing, fp string
		err := tx.QueryRow(ctx, `SELECT batch_id::text,fingerprint FROM batches WHERE actor_id=$1 AND idempotency_key=$2`, actorID, key).Scan(&existing, &fp)
		if err == nil {
			if fp != fingerprint {
				return Batch{}, errConflictKey
			}
			if err := audit(ctx, tx, actorID, requestID, "upload", existing, "replay"); err != nil {
				return Batch{}, err
			}
			return getBatch(ctx, tx, existing)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Batch{}, err
		}
	}
	batch := Batch{Items: make([]Receipt, len(files))}
	err := tx.QueryRow(ctx, `INSERT INTO batches(batch_id,actor_id,actor_login,channel,idempotency_key,fingerprint)
  SELECT gen_random_uuid(),id,login,$2,NULLIF($3,''),CASE WHEN $3='' THEN NULL ELSE $4::text END FROM users WHERE id=$1
  RETURNING batch_id::text`, actorID, channel, key, fingerprint).Scan(&batch.BatchID)
	if err != nil {
		return Batch{}, err
	}

	// Stable digest order prevents deadlocks for opposite multipart orders and
	// preserves the first submitted name for equal digests in the same request.
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return files[order[i]].digest < files[order[j]].digest })
	outcome := "accepted"
	for _, i := range order {
		f := files[i]
		receipt, err := s.registerFile(ctx, tx, actorID, f)
		if err != nil {
			return Batch{}, err
		}
		batch.Items[i] = receipt
		if receipt.Status == "rejected" {
			outcome = "with_rejections"
		}
		_, err = tx.Exec(ctx, `INSERT INTO batch_items(batch_id,position,name,status,sha256,run_id,error_code) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			batch.BatchID, i, receipt.Name, receipt.Status, receipt.SHA256, receipt.RunID, receipt.ErrorCode)
		if err != nil {
			return Batch{}, err
		}
		if receipt.SHA256 != nil {
			if receipt.Status == "new" {
				if err = search.IndexFile(ctx, tx, *receipt.SHA256); err != nil {
					return Batch{}, err
				}
			}
			if err = search.IndexUpload(ctx, tx, batch.BatchID, i); err != nil {
				return Batch{}, err
			}
		}
	}
	return batch, audit(ctx, tx, actorID, requestID, "upload", batch.BatchID, outcome)
}

func (s Service) registerFile(ctx context.Context, tx pgx.Tx, actorID string, f staged) (Receipt, error) {
	item := Receipt{Name: f.name, Status: "rejected"}
	if f.rejection == "" {
		if err := s.publish(f); err != nil {
			f.rejection = "storage_error"
			if errors.Is(err, errConflict) {
				f.rejection = "object_conflict"
			}
		}
	}
	if f.rejection != "" {
		item.ErrorCode = &f.rejection
		return item, nil
	}
	cmd, err := tx.Exec(ctx, `INSERT INTO files(name,sha256,sha1,md5,size,format,mime,header,parse_status,warning)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')) ON CONFLICT(sha256) DO NOTHING`,
		f.name, f.digest, f.sha1, f.md5, f.size, f.format, mimeByFormat[f.format], f.header, f.status, f.warning)
	if err != nil {
		return Receipt{}, err
	}
	var id string
	if cmd.RowsAffected() == 1 {
		item.Status = "new"
		id, err = enqueue(ctx, tx, f.digest, actorID, "")
	} else {
		item.Status = "duplicate"
		err = tx.QueryRow(ctx, `SELECT run_id::text FROM runs WHERE sha256=$1 ORDER BY created_at DESC,run_id DESC LIMIT 1`, f.digest).Scan(&id)
	}
	item.SHA256, item.RunID = &f.digest, &id
	return item, err
}

func enqueue(ctx context.Context, tx pgx.Tx, sha, actorID, key string) (string, error) {
	reason := "auto"
	if key != "" {
		reason = "manual"
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO runs(run_id,sha256,reason,status,version,snapshot,trace,idempotency_key,requested_by)
 SELECT gen_random_uuid(),$1,$2,'queued',coalesce(v.id::text,'initial-v1'),
 coalesce(v.snapshot,'{"entry_id":"end","nodes":{"end":{"kind":"End"}}}'::jsonb),'[]',NULLIF($3,''),$4
 FROM (SELECT 1) seed LEFT JOIN graph_active a ON true LEFT JOIN graph_versions v ON v.id=a.version_id
 RETURNING run_id::text`, sha, reason, key, actorID).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, jobstore.Enqueue(ctx, tx, id)
}

func (s Service) Reanalyze(ctx context.Context, actorID, sha, key, requestID string) (string, error) {
	if key == "" {
		return "", &Problem{422, "validation", "Требуется ключ повтора."}
	}
	var id string
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := lockKey(ctx, tx, 1, actorID, key); err != nil {
			return err
		}
		var previous string
		err := tx.QueryRow(ctx, `SELECT run_id::text,sha256 FROM runs WHERE requested_by=$1 AND idempotency_key=$2`, actorID, key).Scan(&id, &previous)
		if err == nil {
			if sha != previous {
				return errConflictKey
			}
			return audit(ctx, tx, actorID, requestID, "reanalyze", id, "replay")
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var size int64
		err = tx.QueryRow(ctx, "SELECT size FROM files WHERE sha256=$1", sha).Scan(&size)
		if errors.Is(err, pgx.ErrNoRows) {
			return &Problem{404, "not_found", "Файл не найден."}
		}
		if err != nil {
			return err
		}
		file, err := s.OpenVerified(sha, size)
		if err != nil {
			return err
		}
		file.Close()
		id, err = enqueue(ctx, tx, sha, actorID, key)
		if err != nil {
			return err
		}
		return audit(ctx, tx, actorID, requestID, "reanalyze", id, "queued")
	})
	return id, err
}
