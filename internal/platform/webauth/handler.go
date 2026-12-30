// Package webauth authenticates browser requests independently of Mini App initData.
package webauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/people/domain"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

const (
	CallbackPath     = "/api/v1/auth/telegram/callback"
	loginPrefix      = "__Host-hikari_login_"
	maxPendingLogins = 8
	sessionCookie    = "__Host-hikari_session"
	csrfCookie       = "__Host-hikari_csrf"
	sessionSeconds   = 30 * 24 * 60 * 60
)

type Provider interface {
	AuthorizationURL(state, verifier, nonce string) string
	Exchange(ctx context.Context, code, verifier, nonce string) (telegramauth.Identity, error)
}

type People interface {
	SyncTelegramIdentity(context.Context, domain.SyncIdentityCommand) (domain.TelegramIdentity, error)
}

type Handler struct {
	Logger   *slog.Logger
	Origin   string
	Provider Provider
	Pool     *pgxpool.Pool
	People   People
}

type browserKey struct{}

type BrowserIdentity struct {
	Telegram telegramauth.Identity
	PersonID int64
}

func Identity(ctx context.Context) (BrowserIdentity, bool) {
	i, ok := ctx.Value(browserKey{}).(BrowserIdentity)
	return i, ok
}

// Route by the configured public host, never by the presence of a cookie.
// A browser request cannot fall back to the Mini App or the local test gateway.
func (h *Handler) Route(web, other http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(strings.TrimSuffix(r.Host, ":443"), strings.TrimPrefix(h.Origin, "https://")) {
			other.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		switch r.URL.Path {
		case "/api/v1/auth/telegram", CallbackPath:
			if r.Method != http.MethodGet {
				fail(w, 405, "method_not_allowed")
				return
			}
			if r.URL.Path == CallbackPath {
				h.callback(w, r)
			} else {
				h.start(w, r)
			}
		case "/api/v1/auth/logout":
			if r.Method != http.MethodPost {
				fail(w, 405, "method_not_allowed")
				return
			}
			h.authorize(w, r, nil)
		default:
			if !strings.HasPrefix(r.URL.Path, "/api/v1/member/") && !strings.HasPrefix(r.URL.Path, "/api/v1/admin/") {
				http.NotFound(w, r)
				return
			}
			h.authorize(w, r, web)
		}
	})
}

func randomValue() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func digest(value string) []byte {
	d := sha256.Sum256([]byte(value))
	return d[:]
}

// Bound the Cookie header even if several authorizations are abandoned.
// The browser sends the oldest cookies with the same path first.
func trimLoginCookies(w http.ResponseWriter, r *http.Request, keep int) {
	var names []string
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, loginPrefix) {
			names = append(names, c.Name)
		}
	}
	for len(names) > keep {
		setCookie(w, names[0], "", -1)
		names = names[1:]
	}
}

func setCookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: seconds, Secure: true, HttpOnly: name != csrfCookie, SameSite: http.SameSiteLaxMode})
}

func cookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || len(c.Value) != 43 {
		return ""
	}
	return c.Value
}

func safeReturn(raw string) string {
	u, err := url.ParseRequestURI(raw)
	if err != nil || len(raw) > 2048 || !strings.HasPrefix(raw, "/") || strings.HasPrefix(u.Path, "//") ||
		strings.ContainsAny(u.Path, "\\\r\n\t") || strings.HasPrefix(u.Path, "/api/") || u.Path == "/login" {
		return "/"
	}
	return raw
}

func (h *Handler) loginError(w http.ResponseWriter, r *http.Request, code, back string, cause error) {
	h.logFailure(r.Context(), cause)
	http.Redirect(w, r, "/login?error="+code+"&return_to="+url.QueryEscape(back), http.StatusSeeOther)
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	back := safeReturn(r.URL.Query().Get("return_to"))
	if h.Provider == nil {
		h.loginError(w, r, "unavailable", back, failure("start", "not_configured"))
		return
	}
	// Independent cookies also work when two first requests arrive before
	// either tab has received a Set-Cookie response.
	state, nonce, verifier := randomValue(), randomValue(), randomValue()
	_, err := h.Pool.Exec(r.Context(), `INSERT INTO web_login_attempts(binding_hash,nonce,return_to) VALUES ($1,$2,$3)`, digest(state+"."+verifier), nonce, back)
	if err != nil {
		h.loginError(w, r, "unavailable", back, failure("start", "store_attempt_failed"))
		return
	}
	trimLoginCookies(w, r, maxPendingLogins-1)
	// The DB enforces 10 minutes. Keep the binding for another five so
	// a late callback can still recover the original path for a retry.
	setCookie(w, loginPrefix+state, verifier, 15*60)
	http.Redirect(w, r, h.Provider.AuthorizationURL(state, verifier, nonce), http.StatusSeeOther)
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	verifier := cookie(r, loginPrefix+state)
	if len(q["state"]) != 1 || len(state) != 43 || verifier == "" {
		h.loginError(w, r, "expired", "/", failure("callback", "invalid_state_or_cookie"))
		return
	}
	var nonce, back string
	var valid bool
	err := h.Pool.QueryRow(r.Context(), `DELETE FROM web_login_attempts WHERE binding_hash=$1 RETURNING nonce,return_to,expires_at>now()`, digest(state+"."+verifier)).Scan(&nonce, &back, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		h.loginError(w, r, "expired", "/", failure("callback", "attempt_not_found"))
		return
	}
	if err != nil {
		h.loginError(w, r, "unavailable", "/", failure("callback", "read_attempt_failed"))
		return
	}
	setCookie(w, loginPrefix+state, "", -1)
	if !valid {
		h.loginError(w, r, "expired", safeReturn(back), failure("callback", "attempt_expired"))
		return
	}
	if q.Get("error") == "access_denied" {
		h.loginError(w, r, "denied", back, failure("callback", "access_denied"))
		return
	}
	if h.Provider == nil {
		h.loginError(w, r, "unavailable", back, failure("callback", "not_configured"))
		return
	}
	if q.Has("error") {
		h.loginError(w, r, "invalid", back, failure("callback", oauthReason(q.Get("error"))))
		return
	}
	if len(q["code"]) != 1 || q.Get("code") == "" {
		h.loginError(w, r, "invalid", back, failure("callback", "missing_or_duplicate_code"))
		return
	}
	i, err := h.Provider.Exchange(r.Context(), q.Get("code"), verifier, nonce)
	if err != nil {
		h.loginError(w, r, "invalid", back, err)
		return
	}
	if i.TelegramID <= 0 {
		h.loginError(w, r, "invalid", back, failure("profile", "invalid_telegram_id"))
		return
	}
	name := strings.TrimSpace(i.FirstName + " " + i.LastName)
	if name == "" {
		name = strconv.FormatInt(i.TelegramID, 10)
	}
	_, err = h.People.SyncTelegramIdentity(r.Context(), domain.SyncIdentityCommand{TelegramUserID: i.TelegramID, Username: i.Username, DisplayName: name})
	if err != nil {
		h.loginError(w, r, "unavailable", back, failure("profile", "sync_failed"))
		return
	}
	token, csrf := randomValue(), randomValue()
	_, err = h.Pool.Exec(r.Context(), `INSERT INTO web_sessions(token_hash,csrf_hash,telegram_user_id,first_name,last_name)
 VALUES ($1,$2,$3,$4,$5)`, digest(token), digest(csrf), i.TelegramID, i.FirstName, i.LastName)
	if err != nil {
		h.loginError(w, r, "unavailable", back, failure("session", "create_failed"))
		return
	}
	setCookie(w, sessionCookie, token, sessionSeconds)
	setCookie(w, csrfCookie, csrf, sessionSeconds)
	http.Redirect(w, r, safeReturn(back), http.StatusSeeOther)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, next http.Handler) {
	token := cookie(r, sessionCookie)
	if token == "" {
		fail(w, 401, "unauthorized")
		return
	}
	var i BrowserIdentity
	var csrf []byte
	err := h.Pool.QueryRow(r.Context(), `SELECT t.person_id,s.telegram_user_id,coalesce(t.username,''),
 coalesce(s.first_name,t.display_name),coalesce(s.last_name,''),s.csrf_hash
 FROM web_sessions s JOIN telegram_identities t USING(telegram_user_id)
 WHERE s.token_hash=$1 AND s.expires_at>now()`, digest(token)).Scan(
		&i.PersonID, &i.Telegram.TelegramID, &i.Telegram.Username, &i.Telegram.FirstName, &i.Telegram.LastName, &csrf)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, 401, "unauthorized")
		return
	}
	if err != nil {
		fail(w, 503, "service_unavailable")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.Header.Get("Origin") != h.Origin || subtle.ConstantTimeCompare(digest(r.Header.Get("X-Hikari-CSRF")), csrf) != 1 {
			fail(w, 403, "forbidden")
			return
		}
	}
	if next == nil {
		if _, err := h.Pool.Exec(r.Context(), "DELETE FROM web_sessions WHERE token_hash=$1", digest(token)); err != nil {
			fail(w, 503, "service_unavailable")
			return
		}
		setCookie(w, sessionCookie, "", -1)
		setCookie(w, csrfCookie, "", -1)
		trimLoginCookies(w, r, 0)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), browserKey{}, i)))
}

func (h *Handler) Cleanup(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		_, err := h.Pool.Exec(ctx, "DELETE FROM web_login_attempts WHERE expires_at<=now()-interval '5 minutes'; DELETE FROM web_sessions WHERE expires_at<=now()")
		if err != nil && ctx.Err() == nil {
			logger.Warn("browser session cleanup failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
