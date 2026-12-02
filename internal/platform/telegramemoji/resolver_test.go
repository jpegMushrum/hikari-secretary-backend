package telegramemoji

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLoadsOnlyStaticArtworkAndCachesSuccessfulRequests(t *testing.T) {
	for _, tt := range []struct {
		name, sticker, fileID, payload string
		status                         int
	}{
		{"static", `"file_id":"original"`, "original", "\x89PNG\r\n\x1a\n", 200},
		{"animated thumbnail", `"file_id":"animation","is_animated":true,"thumbnail":{"file_id":"thumb"}`, "thumb", "RIFFxxxxWEBPVP8 ", 200},
		{"video without thumbnail", `"file_id":"video","is_video":true`, "", "", 404},
		{"invalid file", `"file_id":"original"`, "original", "<html>", 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := New("test")
			calls := 0
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				var body string
				switch r.URL.Path {
				case "/bottest/getCustomEmojiStickers":
					if r.URL.Query().Get("custom_emoji_ids") != `["42"]` {
						t.Fatal("incorrect emoji request")
					}
					body = `{"ok":true,"result":[{"custom_emoji_id":"42",` + tt.sticker + `}]}`
				case "/bottest/getFile":
					if r.URL.Query().Get("file_id") != tt.fileID || tt.fileID == "" {
						t.Fatal("incorrect file request")
					}
					body = `{"ok":true,"result":{"file_path":"stickers/emoji"}}`
				case "/file/bottest/stickers/emoji":
					body = tt.payload
				default:
					t.Fatal("unexpected request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			load := func() {
				w := httptest.NewRecorder()
				s.Serve(w, httptest.NewRequest("GET", "/", nil), "42")
				if w.Code != tt.status {
					t.Fatalf("status %d", w.Code)
				}
			}
			load()
			if tt.status == 200 {
				load()
				if calls != 3 {
					t.Fatalf("made %d requests", calls)
				}
			}
		})
	}
}

func TestContainsRequiresTypedEmoji(t *testing.T) {
	node := map[string]any{"type": "custom_emoji", "custom_emoji_id": "42"}
	if !Contains(nil, map[string]any{"blocks": []any{node}}, "42") || Contains([]any{node}, nil, "43") || Contains(nil, map[string]any{"custom_emoji_id": "42"}, "42") {
		t.Fatal("unexpected announcement membership")
	}
}
