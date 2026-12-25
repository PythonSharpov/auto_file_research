package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const userCols = "id,login,role,enabled,created_at"
const humans = "role IN ('viewer','analyst','editor','admin')"

func RequireAdmin(ctx context.Context, pool *pgxpool.Pool) error {
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE role='admin' AND enabled AND password_hash IS NOT NULL)`).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return errors.New("initialize the administrator with ./afr admin create")
	}
	return nil
}

// Lock the roster before reading it to serialize demotions, disabling and bootstrap.
func roster(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE")
	return err
}

// Check the session/key and role again inside the transaction. An administrator
// may have been blocked or demoted while their request body was being read.
func authorizeRoster(ctx context.Context, tx pgx.Tx, p principal) error {
	if err := roster(ctx, tx); err != nil {
		return err
	}
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT enabled AND role='admin' AND
 (EXISTS (SELECT 1 FROM sessions WHERE user_id=u.id AND digest=$2 AND expires_at>now())
 OR EXISTS (SELECT 1 FROM api_keys WHERE user_id=u.id AND digest=$3 AND revoked_at IS NULL AND expires_at>now()))
 FROM users u WHERE id=$1`, p.User.ID, p.session, p.key).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return denied
	}
	return nil
}

func Bootstrap(ctx context.Context, pool *pgxpool.Pool, password string, recoverAccess bool) error {
	hash, err := encodePassword(password)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = roster(ctx, tx); err != nil {
		return err
	}
	var id string
	action := "admin_create"
	if recoverAccess {
		action = "admin_recover"
		err = tx.QueryRow(ctx, `UPDATE users SET enabled=true,role='admin',password_hash=$1,
 updated_at=now() WHERE login='admin' RETURNING id`, hash).Scan(&id)
		if err == nil {
			err = revokeAll(ctx, tx, id)
		}
	} else {
		err = tx.QueryRow(ctx, `INSERT INTO users(login,role,password_hash)
 SELECT 'admin','admin',$1 WHERE NOT EXISTS(SELECT 1 FROM users WHERE `+humans+`) RETURNING id`, hash).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("administrator initialization state does not allow this command")
	}
	if err != nil {
		return err
	}
	if err = audit(ctx, tx, "", uuid.NewString(), action, id, "ok"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Login, &u.Role, &u.Enabled, &u.CreatedAt)
	return u, err
}
func (a *API) listUsers(_ http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	rows, err := a.pool.Query(r.Context(), "SELECT "+userCols+" FROM users WHERE "+humans+" ORDER BY login")
	if err != nil {
		return response{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) { return scanUser(row) })
	return ok(map[string]any{"items": items}), err
}
func (a *API) createUser(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	var in struct{ Login, Password, Role string }
	if err := readBody(r, &in); err != nil {
		return response{}, err
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	if !loginRE.MatchString(in.Login) || roles[in.Role] == 0 || in.Login == "watcher" || in.Login == "legacy_unknown" {
		return response{}, invalid
	}
	hash, err := encodePassword(in.Password)
	if err != nil {
		return response{}, err
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	if err = authorizeRoster(ctx, tx, p); err != nil {
		return response{}, err
	}
	u, err := scanUser(tx.QueryRow(ctx, `INSERT INTO users(login,role,password_hash) VALUES ($1,$2,$3) RETURNING `+userCols, in.Login, in.Role, hash))
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) && dbErr.Code == "23505" {
		return response{}, problem{409, "login_taken", "Такой логин уже занят."}
	}
	if err != nil {
		return response{}, err
	}
	if err = logEvent(r, tx, p.User.ID, "create_user", u.ID); err != nil {
		return response{}, err
	}
	return response{201, u}, tx.Commit(ctx)
}
func revokeAll(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE user_id=$1", id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE api_keys SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL", id)
	return err
}
func (a *API) updateUser(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	var in struct {
		Role, Password *string
		Enabled        *bool
	}
	id := r.PathValue("id")
	if !validID(id) {
		return response{}, invalid
	}
	if err := readBody(r, &in); err != nil {
		return response{}, err
	}
	if in.Role == nil && in.Password == nil && in.Enabled == nil || in.Role != nil && roles[*in.Role] == 0 {
		return response{}, invalid
	}
	var hash string
	if in.Password != nil {
		var err error
		hash, err = encodePassword(*in.Password)
		if err != nil {
			return response{}, err
		}
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	if err = authorizeRoster(ctx, tx, p); err != nil {
		return response{}, err
	}
	u, err := scanUser(tx.QueryRow(ctx, `UPDATE users SET role=coalesce($2,role),
 enabled=coalesce($3,enabled),password_hash=coalesce(nullif($4,''),password_hash),
 updated_at=now() WHERE id=$1 AND `+humans+" RETURNING "+userCols, id, in.Role, in.Enabled, hash))
	if err != nil {
		return response{}, err
	}
	var anyAdmin bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE role='admin' AND enabled)").Scan(&anyAdmin); err != nil {
		return response{}, err
	}
	if !anyAdmin {
		return response{}, problem{409, "last_admin", "Должен остаться хотя бы один активный администратор."}
	}
	if !u.Enabled || in.Password != nil {
		if err = revokeAll(ctx, tx, id); err != nil {
			return response{}, err
		}
	}
	actions := []string{}
	if in.Enabled != nil {
		if u.Enabled {
			actions = append(actions, "enable_user")
		} else {
			actions = append(actions, "disable_user")
		}
	}
	if in.Role != nil {
		actions = append(actions, "set_role_"+u.Role)
	}
	if in.Password != nil {
		actions = append(actions, "reset_password")
	}
	for _, action := range actions {
		if err = logEvent(r, tx, p.User.ID, action, id); err != nil {
			return response{}, err
		}
	}
	return ok(u), tx.Commit(ctx)
}
func (a *API) changePassword(w http.ResponseWriter, r *http.Request, p principal) (response, error) {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := readBody(r, &in); err != nil {
		return response{}, err
	}
	if !a.limiter.admit(p.User.Login) {
		return response{}, tooMany
	}
	ctx := r.Context()
	var old string
	if err := a.pool.QueryRow(ctx, "SELECT password_hash FROM users WHERE id=$1 AND enabled", p.User.ID).Scan(&old); err != nil {
		return response{}, err
	}
	if !passwordOK(in.Current, old) {
		return response{}, problem{403, "bad_password", "Неверный текущий пароль."}
	}
	hash, err := encodePassword(in.New)
	if err != nil {
		return response{}, err
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	cmd, err := tx.Exec(ctx, "UPDATE users SET password_hash=$1,updated_at=now() WHERE id=$2 AND password_hash=$3 AND enabled", hash, p.User.ID, old)
	if err != nil {
		return response{}, err
	}
	if cmd.RowsAffected() != 1 {
		return response{}, unauthorized
	}
	if err = revokeAll(ctx, tx, p.User.ID); err != nil {
		return response{}, err
	}
	if err = logEvent(r, tx, p.User.ID, "change_password", p.User.ID); err != nil {
		return response{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return response{}, err
	}
	sessionCookie(w, r, "")
	return response{status: 204}, nil
}

type keyInfo struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

func (a *API) listKeys(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	rows, err := a.pool.Query(r.Context(), `SELECT id,label,created_at,expires_at,revoked_at FROM api_keys WHERE user_id=$1 ORDER BY created_at DESC,id`, p.User.ID)
	if err != nil {
		return response{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyInfo])
	return ok(map[string]any{"items": items}), err
}
func (a *API) createKey(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	var in struct {
		Label string
		Days  int
	}
	if err := readBody(r, &in); err != nil {
		return response{}, err
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || strings.ContainsRune(in.Label, 0) || utf8.RuneCountInString(in.Label) > 64 || in.Days < 1 || in.Days > 365 {
		return response{}, invalid
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, "SELECT id FROM users WHERE id=$1 AND enabled FOR UPDATE", p.User.ID).Scan(&id)
	if err != nil {
		return response{}, err
	}
	token := "afr_" + randomToken()
	var k keyInfo
	err = tx.QueryRow(ctx, `INSERT INTO api_keys(user_id,label,digest,expires_at)
 SELECT $1,$2,$3,now()+make_interval(days=>$4) WHERE EXISTS(SELECT 1 FROM sessions WHERE user_id=$1 AND digest=$5 AND expires_at>now())
 RETURNING id,label,created_at,expires_at`, id, in.Label, digest(token), in.Days, p.session).Scan(&k.ID, &k.Label, &k.CreatedAt, &k.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return response{}, unauthorized
	}
	if err != nil {
		return response{}, err
	}
	if err = logEvent(r, tx, id, "create_key", k.ID); err != nil {
		return response{}, err
	}
	return response{201, map[string]any{"key": k, "token": token}}, tx.Commit(ctx)
}
func (a *API) revokeKey(_ http.ResponseWriter, r *http.Request, p principal) (response, error) {
	id := r.PathValue("id")
	if !validID(id) {
		return response{}, invalid
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	cmd, err := tx.Exec(ctx, "UPDATE api_keys SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 AND user_id=$2", id, p.User.ID)
	if err != nil {
		return response{}, err
	}
	if cmd.RowsAffected() == 0 {
		return response{}, missing
	}
	if err = logEvent(r, tx, p.User.ID, "revoke_key", id); err != nil {
		return response{}, err
	}
	return response{status: 204}, tx.Commit(ctx)
}
