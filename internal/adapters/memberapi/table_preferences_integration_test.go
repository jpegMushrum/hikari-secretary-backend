//go:build integration

package memberapi

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestTablePreferencesAcrossDevices(t *testing.T) {
	router := NewRouter(testPool(t))
	const path = "/api/v1/member/table-preferences"
	const participants = path + "/admin_participants"
	anonymous := httptest.NewRecorder()
	router.ServeHTTP(anonymous, httptest.NewRequest("GET", path, nil))
	if anonymous.Code != 401 {
		t.Fatalf("anonymous access returned %d", anonymous.Code)
	}
	call := func(user int64, endpoint, body, want string) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PATCH"
		}
		w := testRequest(router, user, 100+user, method, endpoint, body)
		var got, expected any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s %s: got %d %s, want %s", method, endpoint, w.Code, w.Body, want)
		}
	}
	call(1, path, "", `{"tables":{}}`)
	if w := testRequest(router, 1, 101, "PATCH", path+"/unknown", `{"reset":true}`); w.Code != 400 {
		t.Fatalf("unknown table returned %d", w.Code)
	}
	call(1, participants, `{"initial":{"visibility":{"status":false},"column_order":["status","name"],"compact_status":true},"changes":{"page_size":20}}`,
		`{"visibility":{"status":false},"column_order":["status","name"],"compact_status":true,"page_size":20}`)
	call(2, path, "", `{"tables":{}}`)
	call(2, participants, `{"changes":{"page_size":10}}`, `{"page_size":10}`)
	call(1, participants, `{"initial":{"page_size":30},"changes":{"visibility":{"name":true},"sorting":{"field":"name","order":"asc"}}}`,
		`{"visibility":{"name":true,"status":false},"column_order":["status","name"],"compact_status":true,"page_size":20,"sorting":{"field":"name","order":"asc"}}`)
	call(1, path+"/member_events", `{"changes":{"page_size":30}}`, `{"page_size":30}`)
	call(1, path+"/admin_people", `{"initial":{"visibility":{"id":false}},"changes":{"visibility":{"visits":false}}}`, `{"visibility":{"id":false,"visits":false}}`)
	call(1, path+"/admin_people", `{"changes":{"visibility":{"id":true}}}`, `{"visibility":{"id":true,"visits":false}}`)
	call(1, path+"/admin_people", `{"changes":{"visibility":{}}}`, `{"visibility":{}}`)
	call(1, participants, `{"reset":true}`, `{}`)
	call(1, participants, `{"initial":{"compact_status":true}}`, `{}`)
	call(1, path, "", `{"tables":{"admin_participants":{},"admin_people":{"visibility":{}},"member_events":{"page_size":30}}}`)
	call(2, path, "", `{"tables":{"admin_participants":{"page_size":10}}}`)
}

func TestConcurrentTablePreferencesKeepFirstImportAndMergeChanges(t *testing.T) {
	router := NewRouter(testPool(t))
	const path = "/api/v1/member/table-preferences"
	if w := testRequest(router, 1, 101, "GET", path, ""); w.Code != 200 {
		t.Fatalf("initial GET: %d", w.Code)
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []string{
		`{"initial":{"page_size":10},"changes":{"visibility":{"id":false}}}`,
		`{"initial":{"page_size":20},"changes":{"column_order":["title","id"],"visibility":{"title":false}}}`,
	} {
		go func() {
			results <- testRequest(router, 1, 101, "PATCH", path+"/member_events", body)
		}()
	}
	var initial float64
	for range 2 {
		w := <-results
		var item map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &item) != nil {
			t.Fatalf("concurrent PATCH: %d %s", w.Code, w.Body)
		}
		size, _ := item["page_size"].(float64)
		if (size != 10 && size != 20) || (initial != 0 && initial != size) {
			t.Fatalf("inconsistent imports: %v, %v", initial, size)
		}
		initial = size
	}
	w := testRequest(router, 1, 101, "GET", path, "")
	var data struct {
		Tables map[string]map[string]any `json:"tables"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
	if item := data.Tables["member_events"]; item["page_size"] != initial || !reflect.DeepEqual(item["visibility"], map[string]any{"id": false, "title": false}) || item["column_order"] == nil {
		t.Fatalf("lost changes after concurrent updates: %s", w.Body)
	}
}
