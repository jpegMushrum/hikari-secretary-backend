package webauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeReturn(t *testing.T) {
	for _, input := range []string{"https://example.org", "//example.org", "/%2Fexample.org", "/\\example.org", "/api/v1/auth/telegram", "/login", "/%0d%0a", "/" + strings.Repeat("x", 2048)} {
		if safeReturn(input) != "/" {
			t.Errorf("accepted return URL %q", input)
		}
	}
	for _, input := range []string{"/events/42", "/admin/ai?status=pending", "/santa"} {
		if safeReturn(input) != input {
			t.Errorf("lost %q", input)
		}
	}
}

func TestLoginUnavailableDoesNotFallbackToMiniApp(t *testing.T) {
	h := Handler{Origin: "https://club.test"}
	router := h.Route(http.NotFoundHandler(), http.NotFoundHandler())
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "https://club.test/api/v1/auth/telegram?return_to=%2Fevents", nil))
	if w.Code != 303 || w.Header().Get("Location") != "/login?error=unavailable&return_to=%2Fevents" {
		t.Fatal(w.Code, w.Header().Get("Location"))
	}
}
