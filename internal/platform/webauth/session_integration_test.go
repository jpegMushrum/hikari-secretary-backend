//go:build integration

package webauth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/memberapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/administrators"
	peoplepg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/people/adapters/postgres"
	peopleapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/people/application"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/httpapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/migrations"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/webauth"
)

const origin = "https://club.test"

type login struct{ nonces map[string]string }

func (l *login) AuthorizationURL(state, verifier, nonce string) string {
	l.nonces[verifier] = nonce
	return "https://login.example/?state=" + state
}
func (l *login) Exchange(_ context.Context, code, verifier, nonce string) (telegramauth.Identity, error) {
	if code != "ok" || l.nonces[verifier] != nonce || nonce == "" {
		return telegramauth.Identity{}, fmt.Errorf("invalid login")
	}
	delete(l.nonces, verifier)
	return telegramauth.Identity{TelegramID: 42, FirstName: "Test User", LastName: "Van Test", Username: "tester"}, nil
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL missing")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("web_test_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") })
	c, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if err = migrations.Run(ctx, c.Conn(), "../../../migrations"); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestBrowserSessions(t *testing.T) {
	pool := database(t)
	people := peopleapp.NewService(peoplepg.NewRepository(pool))
	admins := administrators.New(pool, 99)
	if err := admins.Bootstrap(t.Context(), "42"); err != nil {
		t.Fatal(err)
	}
	api := httpapi.NewRouter(pool, nil, admins, nil, people, nil, memberapi.NewSeasonalRouter(pool, nil, nil, memberapi.RouterOptions{WebBotUsername: "testbot"}))
	h := &webauth.Handler{Origin: origin, Pool: pool, Provider: &login{nonces: make(map[string]string)}, People: people}
	router := h.Route(api, api)
	request := func(method, target string, cookies []*http.Cookie, from, csrf string, want int) *http.Response {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		r.Header.Set("Origin", from)
		r.Header.Set("X-Hikari-CSRF", csrf)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status %d want %d", method, r.URL.Path, w.Code, want)
		}
		return w.Result()
	}
	start := func(back string) (string, []*http.Cookie) {
		resp := request("GET", origin+"/api/v1/auth/telegram?return_to="+url.QueryEscape(back), nil, "", "", 303)
		location, err := resp.Location()
		if err != nil || location.Host != "login.example" {
			t.Fatal("missing Telegram redirect")
		}
		return origin + webauth.CallbackPath + "?state=" + location.Query().Get("state"), resp.Cookies()
	}
	signIn := func() ([]*http.Cookie, string) {
		const back = "/events/42?from=club"
		path, cookies := start(back)
		path += "&code=ok"
		request("GET", path, nil, "", "", 303)
		resp := request("GET", path, cookies, "", "", 303)
		if resp.Header.Get("Location") != back {
			t.Fatal("lost original URL")
		}
		if replay := request("GET", path, cookies, "", "", 303); !strings.HasPrefix(replay.Header.Get("Location"), "/login?error=expired") {
			t.Fatal("accepted replay")
		}
		var csrf string
		var session []*http.Cookie
		for _, c := range resp.Cookies() {
			if c.MaxAge < 0 {
				continue
			}
			if !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != "/" || c.MaxAge != 30*86400 || c.HttpOnly != (c.Name != "__Host-hikari_csrf") {
				t.Fatal("unsafe cookie flags or wrong lifetime")
			}
			if !c.HttpOnly {
				csrf = c.Value
			}
			session = append(session, c)
		}
		if len(session) != 2 || csrf == "" {
			t.Fatal("missing session or CSRF cookie")
		}
		return session, csrf
	}
	member := "/api/v1/member/me"
	admin := origin + "/api/v1/admin/me"
	logout := origin + "/api/v1/auth/logout"
	request("GET", origin+member, nil, "", "", 401)
	request("GET", origin+"/internal/bot/v1/people/identity", nil, "", "", 404)
	request("GET", "https://mini.club.test/api/v1/auth/telegram", nil, "", "", 404)
	// Finish both initial logins in reverse order using one browser cookie jar.
	{
		// Neither request has seen the other's response yet.
		a, cookiesA := start("/events/42")
		b, cookiesB := start("/santa")
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		site, _ := url.Parse(origin)
		jar.SetCookies(site, cookiesA)
		jar.SetCookies(site, cookiesB)
		for _, attempt := range []struct{ path, back string }{{b, "/santa"}, {a, "/events/42"}} {
			resp := request("GET", attempt.path+"&code=ok", jar.Cookies(site), "", "", 303)
			if resp.Header.Get("Location") != attempt.back {
				t.Fatal("login displaced by another tab")
			}
			jar.SetCookies(site, resp.Cookies())
			request("GET", origin+member, jar.Cookies(site), "", "", 200)
		}
		if len(jar.Cookies(site)) != 2 {
			t.Fatal("completed attempts left temporary cookies behind")
		}
	}
	path, attempt := start("/events/42")
	other := request("GET", origin+"/api/v1/auth/telegram?return_to=/santa", attempt, "", "", 303)
	otherLocation, err := other.Location()
	if err != nil {
		t.Fatal(err)
	}
	otherPath := origin + webauth.CallbackPath + "?state=" + otherLocation.Query().Get("state")
	if c := other.Cookies()[0]; !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 15*60 {
		t.Fatal("login cookie must remain available for retry after the 10-minute deadline")
	}
	if wrong := request("GET", otherPath+"&code=ok", attempt, "", "", 303); !strings.HasPrefix(wrong.Header.Get("Location"), "/login?error=expired") {
		t.Fatal("accepted another tab's cookie")
	}
	both := append(attempt, other.Cookies()...)
	if denied := request("GET", path+"&error=access_denied", both, "", "", 303); !strings.HasPrefix(denied.Header.Get("Location"), "/login?error=denied") {
		t.Fatal("denial not handled")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE web_login_attempts SET expires_at=now()-interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	expired := request("GET", otherPath+"&code=ok", both, "", "", 303)
	if expired.Header.Get("Location") != "/login?error=expired&return_to=%2Fsanta" {
		t.Fatal("expired login lost original path")
	}
	first, csrf := signIn()
	second, csrf2 := signIn()
	request("GET", "https://mini.club.test"+member, first, "", "", 401)
	if _, err := pool.Exec(t.Context(), "UPDATE telegram_identities SET display_name='Newer name' WHERE telegram_user_id=42"); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{origin + member, admin} {
		res := request("GET", endpoint, first, "", "", 200)
		var me map[string]any
		if err := json.NewDecoder(res.Body).Decode(&me); err != nil || me["first_name"] != "Test User" || me["last_name"] != "Van Test" {
			t.Fatalf("lost separate name fields on %s", endpoint)
		}
	}
	var current string
	if err := pool.QueryRow(t.Context(), "SELECT display_name FROM telegram_identities WHERE telegram_user_id=42").Scan(&current); err != nil || current != "Newer name" {
		t.Fatal("browser session overwrote the latest identity")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE web_sessions SET first_name=NULL,last_name=NULL"); err != nil {
		t.Fatal(err)
	}
	legacy := request("GET", origin+member, first, "", "", 200)
	var oldProfile map[string]any
	if err := json.NewDecoder(legacy.Body).Decode(&oldProfile); err != nil || oldProfile["first_name"] != "Newer name" || oldProfile["last_name"] != "" {
		t.Fatal("legacy session lost the original display name")
	}
	if err := admins.Set(t.Context(), 99, 42, false); err != nil {
		t.Fatal(err)
	}
	request("GET", admin, first, "", "", 403)
	request("GET", origin+member, first, "", "", 200)
	request("POST", logout, first, origin, "", 403)
	request("POST", logout, first, origin, csrf2, 403)
	request("POST", logout, first, "https://other.test", csrf, 403)
	request("POST", logout, first, origin, csrf, 204)
	request("GET", origin+member, first, "", "", 401)
	request("GET", origin+member, second, "", "", 200)
	if _, err := pool.Exec(context.Background(), "UPDATE web_sessions SET expires_at=now()"); err != nil {
		t.Fatal(err)
	}
	request("GET", origin+member, second, "", "", 401)
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM telegram_identities").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate profile or SQL error", err)
	}
}
