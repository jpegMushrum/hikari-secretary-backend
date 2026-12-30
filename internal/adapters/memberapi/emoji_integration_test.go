//go:build integration

package memberapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/adminapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/administrators"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/httpapi"
)

func TestAnnouncementEmojiAccess(t *testing.T) {
	pool := testPool(t)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO events(id,title,starts_at,ends_at) OVERRIDING SYSTEM VALUE VALUES (10,'Open',now(),now()+interval '1 hour'),(20,'Private',now(),now()+interval '1 hour');
		INSERT INTO publications(id,creator_telegram_id,text,status,entities,rich_message) VALUES
		(1,99,'⭐','sent','[{"type":"custom_emoji","offset":0,"length":1,"custom_emoji_id":"123","extra":"private"}]',
		 '{"blocks":[{"type":"paragraph","text":{"type":"custom_emoji","custom_emoji_id":"456","alternative_text":"🌟","extra":"private"}}],"private":{"type":"custom_emoji","custom_emoji_id":"999"}}'),
		(2,99,'🏆','draft','[{"type":"custom_emoji","offset":0,"length":2,"custom_emoji_id":"789"}]',NULL);
		INSERT INTO event_publication_references(event_id,provider,external_publication_id,published) VALUES
		(10,'hikari_publishing','1',true),(20,'hikari_publishing','2',false);`)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(w http.ResponseWriter, _ *http.Request, id string) { _, _ = w.Write([]byte(id)) }
	auth := santaTestIdentities{"admin": {TelegramID: 41}, "member": {TelegramID: 42}}
	handler := httpapi.NewRouter(pool, auth, administrators.New(pool, 41), nil, nil, nil,
		NewSeasonalRouter(pool, nil, nil, RouterOptions{ServeEmoji: serve}), (&adminapi.Management{Pool: pool, ServeEmoji: serve}).Router(http.NotFoundHandler()))
	const member = "/api/v1/member/events/"
	const admin = "/api/v1/admin/publications/"
	call := func(token, path string, status int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "tma "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s as %s: got %d %s, want %d", path, token, w.Code, w.Body, status)
		}
		return w.Body.String()
	}
	body := call("member", member+"10", 200)
	if !strings.Contains(body, `"custom_emoji_id":"123"`) || !strings.Contains(body, `"alternative_text":"🌟"`) || strings.Contains(body, "private") || strings.Contains(body, "999") {
		t.Fatal("event preview must expose only public emoji and their fallback")
	}
	for _, id := range []string{"123", "456"} {
		if call("member", member+"10/emoji/"+id, 200) != id {
			t.Fatal("unexpected member emoji")
		}
	}
	call("", member+"10/emoji/123", 401)
	call("member", admin+"1/emoji/123", 403)
	call("member", member+"10/emoji/999", 404)
	call("member", member+"10/emoji/789", 404)
	call("member", member+"20/emoji/789", 404)
	call("member", member+"10/emoji/bad", 400)
	call("admin", admin+"2/emoji/bad", 400)
	call("admin", admin+"2/emoji/123", 404)
	if call("admin", admin+"2/emoji/789", 200) != "789" {
		t.Fatal("admin should see draft emoji")
	}
}
