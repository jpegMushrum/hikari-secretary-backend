package memberapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTablePreferencesRejectInvalidChanges(t *testing.T) {
	for _, body := range []string{
		`{}`, `null`, `{"initial":null}`, `{"changes":false}`, `{"reset":false}`,
		`{"reset":true,"initial":{}}`, `{"reset":true,"changes":{}}`,
		`{"person_id":1,"changes":{"page_size":10}}`, `{"initial":{"search":"term"}}`,
		`{"changes":{"page":2}}`, `{"changes":{"page_size":11}}`, `{"changes":{"page_size":"20"}}`,
		`{"changes":{"sorting":{"field":"id","order":"DESC"}}}`,
		`{"changes":{"sorting":{"field":"username","order":"asc"}}}`,
		`{"changes":{"sorting":{"field":"id","order":"asc","extra":false}}}`,
		`{"changes":{"column_order":["id","id"]}}`, `{"changes":{"column_order":[null]}}`,
		`{"changes":{"column_order":["bad name"]}}`, `{"changes":{"column_order":{}}}`,
		`{"changes":{"visibility":{"user":null}}}`, `{"changes":{"visibility":{"__proto__":false}}}`,
		`{"changes":{"visibility":{"` + strings.Repeat("a", 65) + `":true}}}`,
		`{"changes":{"compact_status":true}}`, `{"reset":true}{}`,
		strings.Repeat(" ", 32<<10) + `{"reset":true}`,
	} {
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
		r.SetPathValue("table", "member_events")
		w := httptest.NewRecorder()
		new(Handler).updateTablePreferences(w, r)
		if w.Code != 400 {
			t.Errorf("expected 400 for %.100s, got %d", body, w.Code)
		}
	}
}
