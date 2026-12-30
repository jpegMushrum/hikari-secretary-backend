//go:build integration

package memberapi

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/administrators"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/httpapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/serviceauth"
)

func TestAdministratorRolesAcrossClients(t *testing.T) {
	pool := testPool(t)
	admins := administrators.New(pool, 41)
	if err := admins.Bootstrap(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	auth := santaTestIdentities{
		"owner": {TelegramID: 41, FirstName: "Owner"},
		"user":  {TelegramID: 42, FirstName: "Alice"},
	}
	api := httpapi.NewRouter(pool, auth, admins, serviceauth.NewValidator("service"), nil, nil, NewRouter(pool))
	const panel = "/api/v1/admin/administrators"
	const bot = "/internal/bot/v1/administrators"
	const me = "/api/v1/member/me"
	const owner, user = "tma owner", "tma user"
	call := func(token, method, path string, want int, target any) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", token)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		if target != nil {
			if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkBot := func(ids ...int64) {
		t.Helper()
		var result struct {
			IDs []int64 `json:"telegram_ids"`
		}
		call("Bearer service", "GET", bot, 200, &result)
		if !slices.Equal(result.IDs, ids) {
			t.Fatalf("bot sees %v, want %v", result.IDs, ids)
		}
	}
	call(owner, "GET", bot, 401, nil)
	call("Bearer service", "GET", panel, 401, nil)
	call(owner, "PUT", panel+"/42", 404, nil)
	call(owner, "DELETE", panel+"/41", 403, nil)
	call(user, "GET", me, 200, nil)
	call(user, "PUT", panel+"/42", 403, nil)
	checkBot(41)
	call(owner, "PUT", panel+"/42", 204, nil)
	checkBot(41, 42)
	var list struct {
		Items []administrators.Administrator `json:"items"`
	}
	call(owner, "GET", panel, 200, &list)
	if len(list.Items) != 2 || !list.Items[0].IsSuperadmin || list.Items[1].DisplayName != "Alice" {
		t.Fatalf("unexpected administrators: %+v", list.Items)
	}
	var profile map[string]any
	call(user, "GET", me, 200, &profile)
	if profile["is_admin"] != true || profile["is_superadmin"] != false {
		t.Fatal("incorrect granted role")
	}
	call(user, "GET", "/api/v1/admin/me", 200, nil)
	call(user, "GET", panel, 403, nil)
	call(user, "DELETE", panel+"/41", 403, nil)
	call(user, "PUT", panel+"/43", 403, nil)
	call(owner, "DELETE", panel+"/42", 204, nil)
	checkBot(41)
	call(user, "GET", "/api/v1/admin/me", 403, nil)
	call(user, "GET", me, 200, &profile)
	if profile["is_admin"] != false {
		t.Fatal("revoked role still active")
	}
}
