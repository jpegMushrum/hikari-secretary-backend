//go:build integration

package adminapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/requestcontext"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

func TestPersonalScheduleTemplates(t *testing.T) {
	pool := managementSortTestPool(t)
	router := (&Management{Pool: pool}).Router(http.NotFoundHandler())
	call := func(owner int64, method, suffix string, body any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/v1/admin/event-templates"+suffix, bytes.NewReader(raw))
		req = req.WithContext(requestcontext.WithAdministrator(req.Context(), telegramauth.Identity{TelegramID: owner}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, suffix, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	input := templateInput{weeklySchedule: weeklySchedule{"Saturday", 6, "17:00", "19:00"}, RequestKey: "same-key"}
	original := call(42, "POST", "", input, 200)
	var created templateInfo
	if err := json.Unmarshal(original, &created); err != nil || created.ID < 1 || created.Revision != 1 || created.weeklySchedule != input.weeklySchedule {
		t.Fatalf("created %s: %v", original, err)
	}
	if !bytes.Equal(call(42, "POST", "", input, 200), original) {
		t.Fatal("retry created another row")
	}
	path := fmt.Sprintf("/%d", created.ID)
	revision := map[string]int{"revision": 1}
	call(42, "POST", path+"/apply", revision, 200)
	call(42, "POST", path+"/drafts", revision, 404)
	if data := call(99, "GET", "", nil, 200); string(bytes.TrimSpace(data)) != "[]" {
		t.Fatalf("another administrator saw templates: %s", data)
	}
	other := call(99, "POST", "", input, 200)
	if bytes.Equal(original, other) {
		t.Fatal("request keys must be scoped to the owner")
	}
	call(99, "POST", path+"/apply", revision, 404)
	call(99, "POST", path+"/delete", revision, 404)
	input.EndTime = "21:00"
	update := templateUpdate{weeklySchedule: input.weeklySchedule, Revision: 1}
	call(99, "PUT", path, update, 404)
	call(42, "POST", "", input, 409)
	extra := map[string]any{"name": "Unexpected field", "weekday": 6, "start_time": "17:00", "end_time": "19:00", "request_key": "wrong", "revision": 1}
	call(42, "POST", "", extra, 400)
	call(42, "PUT", path, extra, 400)
	call(42, "PUT", path, update, 200)
	call(42, "PUT", path, update, 409)
	call(42, "POST", path+"/apply", revision, 409)
	call(42, "POST", path+"/delete", revision, 409)
	revision["revision"] = 2
	call(42, "POST", path+"/delete", revision, 204)
	call(42, "POST", path+"/apply", revision, 404)
	if data := call(42, "GET", "", nil, 200); string(bytes.TrimSpace(data)) != "[]" {
		t.Fatalf("deleted template listed: %s", data)
	}
	input.EndTime = "19:00"
	call(42, "POST", "", input, 409)
	for _, invalid := range []weeklySchedule{
		{"", 6, "18:00", "19:00"}, {"Bad weekday", 0, "18:00", "19:00"}, {"Bad time", 6, "9:03", "19:00"},
		{"Midnight", 6, "24:00", "19:00"}, {"Equal", 6, "17:00", "17:00"},
	} {
		call(42, "POST", "", templateInput{weeklySchedule: invalid, RequestKey: "invalid"}, 400)
	}
}
