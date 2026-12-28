package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

const cookieName = "afr_session"
const sessionLife = 8 * time.Hour
const argonPrefix = "$argon2id$v=19$m=19456,t=2,p=1$"

var loginRE = regexp.MustCompile("^[a-z0-9][a-z0-9_.-]{2,63}$")
var roles = map[string]int{"viewer": 1, "analyst": 2, "editor": 3, "admin": 4}

type User struct {
	ID        string    `json:"id"`
	Login     string    `json:"login"`
	Role      string    `json:"role"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}
type principal struct {
	User    User   `json:"user"`
	CSRF    string `json:"csrf_token"`
	session string
	key     string
}

func (p principal) can(role string) bool {
	return roles[role] != 0 && roles[p.User.Role] >= roles[role] && p.User.Enabled
}

func randomToken() string {
	var buf [32]byte
	rand.Read(buf[:])
	return base64.RawURLEncoding.EncodeToString(buf[:])
}
func digest(raw string) string { b := sha256.Sum256([]byte(raw)); return hex.EncodeToString(b[:]) }

// Limit the total RAM spent hashing across logins, resets and account creation.
var hashing = make(chan struct{}, 4)

func derive(password string, salt []byte) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, 2, 19456, 1, 32)
}
func encodePassword(password string) (string, error) {
	n := utf8.RuneCountInString(password)
	if n < 12 || n > 256 || strings.TrimSpace(password) == "" {
		return "", problem{422, "password_length", "Используйте пароль длиной от 12 до 256 символов."}
	}
	var salt [16]byte
	rand.Read(salt[:])
	b := base64.RawStdEncoding
	return argonPrefix + b.EncodeToString(salt[:]) + "$" + b.EncodeToString(derive(password, salt[:])), nil
}
func passwordOK(password, encoded string) bool {
	tail, ok := strings.CutPrefix(encoded, argonPrefix)
	left, right, sep := strings.Cut(tail, "$")
	salt, e1 := base64.RawStdEncoding.DecodeString(left)
	hash, e2 := base64.RawStdEncoding.DecodeString(right)
	if !ok || !sep || e1 != nil || e2 != nil || len(salt) != 16 || len(hash) != 32 {
		// Unknown account and incorrect password take the same expensive path.
		derive(password, make([]byte, 16))
		return false
	}
	return subtle.ConstantTimeCompare(derive(password, salt), hash) == 1
}

// A bounded window per login plus a global window for rotating names.
// No client-controlled forwarded headers are trusted behind nginx.
type attempts struct {
	mu     sync.Mutex
	until  time.Time
	counts map[string]int
	total  int
}

func (l *attempts) admit(name string) bool { return l.admitMax(name, 10, 120) }
func (l *attempts) admitMax(name string, perUser, total int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !now.Before(l.until) {
		l.until = now.Add(time.Minute)
		l.counts = make(map[string]int)
		l.total = 0
	}
	if l.total >= total || l.counts[name] >= perUser {
		return false
	}
	l.total++
	l.counts[name]++
	return true
}

func (a *API) origin(r *http.Request) bool {
	return len(r.Header.Values("Origin")) == 1 && a.origins[r.Header.Get("Origin")]
}

var badOrigin = problem{403, "origin", "Недопустимый источник запроса."}
var badLogin = problem{401, "bad_credentials", "Проверьте логин и пароль."}
var tooMany = problem{429, "rate_limited", "Слишком много попыток. Повторите через минуту."}

func (a *API) authorize(r *http.Request, browser bool) (principal, error) {
	var p principal
	var sql, raw string
	_, hasAuth := r.Header["Authorization"]
	if hasAuth {
		auth := r.Header.Get("Authorization")
		if browser || len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(auth, "Bearer ") {
			return p, unauthorized
		}
		if r.Method != "GET" && r.Header.Get("Origin") != "" && !a.origin(r) {
			return p, badOrigin
		}
		raw = strings.TrimPrefix(auth, "Bearer ")
		p.key = digest(raw)
		sql = `SELECT u.id,u.login,u.role,u.enabled,u.created_at,'' FROM api_keys k JOIN users u ON u.id=k.user_id
 WHERE k.digest=$1 AND k.revoked_at IS NULL AND k.expires_at>now() AND u.enabled`
	} else {
		c, err := r.Cookie(cookieName)
		if err != nil {
			return p, unauthorized
		}
		raw = c.Value
		p.session = digest(raw)
		sql = `SELECT u.id,u.login,u.role,u.enabled,u.created_at,s.csrf_token FROM sessions s JOIN users u ON u.id=s.user_id
 WHERE s.digest=$1 AND s.expires_at>now() AND u.enabled`
	}
	if raw == "" || len(raw) > 128 {
		return principal{}, unauthorized
	}
	u := &p.User
	err := a.pool.QueryRow(r.Context(), sql, digest(raw)).Scan(&u.ID, &u.Login, &u.Role, &u.Enabled, &u.CreatedAt, &p.CSRF)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal{}, unauthorized
	}
	if err != nil {
		return principal{}, err
	}
	if !hasAuth && r.Method != "GET" && r.Method != "HEAD" {
		if !a.origin(r) {
			return principal{}, badOrigin
		}
		if p.CSRF == "" || subtle.ConstantTimeCompare([]byte(p.CSRF), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
			return principal{}, problem{403, "csrf", "Обновите страницу для подтверждения запроса."}
		}
	}
	return p, nil
}

type auditDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func audit(ctx context.Context, db auditDB, actor, request, action, target, outcome string) error {
	var id int64
	return db.QueryRow(ctx, `INSERT INTO audit_events(actor_id,request_id,action,target,outcome)
 VALUES(NULLIF($1,'')::uuid,$2,$3,$4,$5) RETURNING id`, actor, request, action, target, outcome).Scan(&id)
}
func logEvent(r *http.Request, db auditDB, actor, action, target string) error {
	return audit(r.Context(), db, actor, r.Header.Get("X-Request-ID"), action, target, "ok")
}
func sessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := int(sessionLife.Seconds())
	if token == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, MaxAge: maxAge, Path: prefix, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || strings.HasPrefix(r.Header.Get("Origin"), "https://")})
}
func (a *API) login(w http.ResponseWriter, r *http.Request, _ principal) (response, error) {
	if !a.origin(r) {
		return response{}, badOrigin
	}
	var in struct{ Login, Password string }
	if err := readBody(r, &in); err != nil {
		return response{}, err
	}
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	if !loginRE.MatchString(in.Login) {
		return response{}, badLogin
	}
	if !a.limiter.admit(in.Login) {
		return response{}, tooMany
	}
	ctx := r.Context()
	var p principal
	u := &p.User
	var encoded string
	err := a.pool.QueryRow(ctx, `SELECT id,login,role,enabled,created_at,password_hash FROM users WHERE login=$1 AND password_hash IS NOT NULL`, in.Login).Scan(&u.ID, &u.Login, &u.Role, &u.Enabled, &u.CreatedAt, &encoded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return response{}, err
	}
	if !passwordOK(in.Password, encoded) || !p.can("viewer") {
		if err := audit(ctx, a.pool, u.ID, r.Header.Get("X-Request-ID"), "login", "", "denied"); err != nil {
			return response{}, err
		}
		return response{}, badLogin
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	// Re-check the password version under a lock before issuing a session.
	err = tx.QueryRow(ctx, `SELECT role FROM users WHERE id=$1 AND enabled AND password_hash=$2 FOR UPDATE`, u.ID, encoded).Scan(&u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return response{}, badLogin
	}
	if err != nil {
		return response{}, err
	}
	var old string
	if c, e := r.Cookie(cookieName); e == nil {
		old = digest(c.Value)
	}
	if _, err = tx.Exec(ctx, "DELETE FROM sessions WHERE expires_at<=now() OR digest=$1", old); err != nil {
		return response{}, err
	}
	token := randomToken()
	p.CSRF = randomToken()
	if _, err = tx.Exec(ctx, "INSERT INTO sessions(digest,user_id,csrf_token,expires_at) VALUES($1,$2,$3,now()+interval '8 hours')", digest(token), u.ID, p.CSRF); err != nil {
		return response{}, err
	}
	if err = logEvent(r, tx, u.ID, "login", u.ID); err != nil {
		return response{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return response{}, err
	}
	sessionCookie(w, r, token)
	return ok(p), nil
}
func (a *API) logout(w http.ResponseWriter, r *http.Request, p principal) (response, error) {
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "DELETE FROM sessions WHERE digest=$1", p.session); err != nil {
		return response{}, err
	}
	if err = logEvent(r, tx, p.User.ID, "logout", p.User.ID); err != nil {
		return response{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return response{}, err
	}
	sessionCookie(w, r, "")
	return response{status: 204}, nil
}
