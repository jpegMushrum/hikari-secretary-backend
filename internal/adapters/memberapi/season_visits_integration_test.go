//go:build integration

package memberapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/adminapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/mascotapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/administrators"
	mascotpg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/mascot/adapters/postgres"
	santapg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/santa/adapters/postgres"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/httpapi"
)

func TestSeasonVisitsFollowPersonAndAccessibleSeason(t *testing.T) {
	ctx := context.Background()
	db := testPool(t)
	santa := santapg.NewRepository(db, 41)
	mascot := &mascotapi.Handler{Repo: mascotpg.NewRepository(db)}
	auth := santaTestIdentities{"admin": {TelegramID: 41}, "alice": {TelegramID: 42}, "bob": {TelegramID: 43}}
	handler := httpapi.NewRouter(db, auth, administrators.New(db, 41), nil, nil, nil,
		NewSeasonalRouter(db, santa, mascot, RouterOptions{}), (&adminapi.Management{Pool: db, Santa: santa, Mascot: mascot}).Router(http.NotFoundHandler()))

	call := func(token, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "tma "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s as %s returned %d %s, want %d", method, path, token, w.Code, w.Body, status)
		}
		return w
	}
	visibility := func(token, base string, id int64, unread bool) {
		t.Helper()
		w := call(token, "GET", base+"/visibility", "", 200)
		var got struct {
			Visible   bool  `json:"visible"`
			SeasonID  int64 `json:"season_id"`
			Unvisited *bool `json:"unvisited"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.SeasonID != id ||
			got.Visible != (id > 0) || got.Unvisited == nil || *got.Unvisited != unread {
			t.Fatalf("%s as %s: got %s, want season %d, unvisited %v", base, token, w.Body, id, unread)
		}
	}
	for _, spec := range []struct{ event, insert, open, close string }{
		{"santa", "INSERT INTO santa_seasons DEFAULT VALUES RETURNING id", "UPDATE santa_seasons SET status='open' WHERE id=$1", "UPDATE santa_seasons SET status='closed' WHERE id=$1"},
		{"mascot", "INSERT INTO mascot_seasons DEFAULT VALUES RETURNING id", "UPDATE mascot_seasons SET phase='submissions',deadline=now()+interval '1 day' WHERE id=$1", "UPDATE mascot_seasons SET phase='closed' WHERE id=$1"},
	} {
		member, admin := "member/"+spec.event, "admin/"+spec.event
		visibility("alice", member, 0, false)
		var lastID int64
		for season := 0; season < 2; season++ {
			var id int64
			if err := db.QueryRow(ctx, spec.insert).Scan(&id); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"season_id":%d}`, id)
			visibility("alice", member, 0, false)
			visibility("admin", admin, id, false)
			call("alice", "POST", member+"/visit", body, 404)
			if _, err := db.Exec(ctx, spec.open, id); err != nil {
				t.Fatal(err)
			}
			if lastID > 0 {
				call("alice", "POST", member+"/visit", fmt.Sprintf(`{"season_id":%d}`, lastID), 404)
			}
			call("alice", "GET", member, "", 200)
			visibility("alice", member, id, true)
			call("invalid", "POST", member+"/visit", body, 401)
			call("alice", "POST", member+"/visit", `{"season_id":0}`, 400)
			call("alice", "POST", member+"/visit", `{"season_id":1,"person_id":43}`, 400)
			call("alice", "POST", member+"/visit", body, 204)
			call("alice", "POST", member+"/visit", body, 204)
			visibility("alice", member, id, false)
			visibility("bob", member, id, true)
			visibility("admin", admin, id, true)
			call("admin", "POST", member+"/visit", body, 204)
			visibility("admin", admin, id, false)
			if _, err := db.Exec(ctx, spec.close, id); err != nil {
				t.Fatal(err)
			}
			visibility("alice", member, 0, false)
			call("alice", "POST", member+"/visit", body, 404)
			lastID = id
		}
	}
}
