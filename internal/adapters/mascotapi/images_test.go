package mascotapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/mascotmedia"
)

type uploadRepo struct {
	Repository
	reserved, released string
}

func (r *uploadRepo) ReserveUpload(_ context.Context, _, _ int64, key string) error {
	r.reserved = key
	return nil
}

func (r *uploadRepo) ReleaseReservation(_ context.Context, _ int64, key string) error {
	r.released = key
	return nil
}

type rejectedUploadStore struct {
	Objects
	t *testing.T
}

func (s rejectedUploadStore) Put(context.Context, string, []byte, string) error {
	s.t.Fatal("rejected image reached object storage")
	return nil
}

func TestUploadRejectsInvalidImagesBeforeStorage(t *testing.T) {
	pngData := func(width, height int) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	for _, tt := range []struct {
		name   string
		data   []byte
		status int
		code   string
	}{
		{"pixels", pngData(3835, 4179), 400, "image_dimensions_exceeded"},
		{"side", pngData(8193, 1), 400, "image_dimensions_exceeded"},
		{"bytes", make([]byte, mascotmedia.MaxBytes+1), 413, "image_too_large"},
		{"unsupported", []byte("<svg/>"), 400, "invalid_image"},
		{"truncated", pngData(1, 1)[:40], 400, "invalid_image"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &uploadRepo{}
			h := Handler{Repo: repo, Objects: rejectedUploadStore{t: t}}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/member/mascot/images?season_id=1", bytes.NewReader(tt.data))
			w := httptest.NewRecorder()
			h.upload(w, req, 1)

			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != tt.status || body["error"] != tt.code {
				t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, tt.status, tt.code)
			}
			if repo.reserved == "" || repo.released != repo.reserved {
				t.Fatal("upload did not release its reservation")
			}
		})
	}
}
