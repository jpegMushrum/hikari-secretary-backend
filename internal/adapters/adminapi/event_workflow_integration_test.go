//go:build integration

package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/botapi"
	publishingpg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/adapters/postgres"
	publishing "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/application"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/requestcontext"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

// Exercise the same attachment across upload, schedule selection, event setup,
// preview and delivery. Neither worker call contacts Telegram.
func TestForwardWithPersonalScheduleAndPrivateMedia(t *testing.T) {
	endpoint := os.Getenv("TEST_ANNOUNCEMENT_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("requires TEST_ANNOUNCEMENT_S3_ENDPOINT")
	}
	pool := managementSortTestPool(t)
	t.Setenv("APP_ENV", "development")
	t.Setenv("ANNOUNCEMENT_S3_ENDPOINT", endpoint)
	t.Setenv("ANNOUNCEMENT_S3_BUCKET", os.Getenv("TEST_ANNOUNCEMENT_S3_BUCKET"))
	t.Setenv("ANNOUNCEMENT_S3_PREFIX", fmt.Sprintf("event-workflow-%d", time.Now().UnixNano()))
	t.Setenv("ANNOUNCEMENT_S3_REGION", "us-east-1")
	t.Setenv("ANNOUNCEMENT_S3_ACCESS_KEY_ID", "local")
	t.Setenv("ANNOUNCEMENT_S3_SECRET_ACCESS_KEY", "local")
	targets := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(targets, []byte(`{"telegram":[{"key":"original","name":"Club","chat_id":"@club"},{"key":"copy","name":"Lobby","chat_id":"@lobby"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TARGETS_PATH", targets)
	repo := publishingpg.NewRepository(pool)
	service := publishing.NewService(repo)
	admin := (&Management{Pool: pool, Publications: service}).Router(http.NotFoundHandler())
	bot := botapi.NewRouter(pool, nil, service)
	call := func(router http.Handler, method, path string, body []byte, status int) []byte {
		t.Helper()
		r := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, bytes.NewReader(body))
		request = request.WithContext(requestcontext.WithAdministrator(request.Context(), telegramauth.Identity{TelegramID: 42}))
		router.ServeHTTP(r, request)
		if r.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body)
		}
		return r.Body.Bytes()
	}
	const root = "/api/v1/admin"
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	var media struct{ ID string }
	if err := json.Unmarshal(call(admin, "POST", root+"/media", img.Bytes(), 201), &media); err != nil {
		t.Fatal(err)
	}
	var draft, template struct{ ID int64 }
	body := fmt.Sprintf(`{"text":"Weekly","media_ids":[%q]}`, media.ID)
	if err := json.Unmarshal(call(admin, "POST", root+"/publications", []byte(body), 201), &draft); err != nil {
		t.Fatal(err)
	}
	body = `{"name":"Weekly","weekday":6,"start_time":"17:00","end_time":"19:00","request_key":"setup"}`
	if err := json.Unmarshal(call(admin, "POST", root+"/event-templates", []byte(body), 200), &template); err != nil {
		t.Fatal(err)
	}
	var occurrence scheduledOccurrence
	if err := json.Unmarshal(call(admin, "POST", fmt.Sprintf("%s/event-templates/%d/apply", root, template.ID), []byte(`{"revision":1}`), 200), &occurrence); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/publications/%d", root, draft.ID)
	if got := call(admin, "GET", path+"/media/0", nil, 200); !bytes.Equal(got, img.Bytes()) {
		t.Fatal("applying a schedule changed the photo")
	}
	// Administrator can adjust the suggested time before saving the draft.
	body = fmt.Sprintf(`{"event":{"title":"Meeting","starts_at":%q,"ends_at":%q},"target_keys":["original"],"delivery_mode":"forward","reposts":[{"target_key":"copy"}]}`,
		occurrence.StartsAt.Add(time.Hour).Format(time.RFC3339), occurrence.EndsAt.Add(time.Hour).Format(time.RFC3339))
	call(admin, "PUT", path+"/settings", []byte(body), 200)
	call(admin, "POST", path+"/schedule", []byte("{}"), 200)
	call(bot, "POST", "/internal/bot/v1/reposts/claim", nil, 204)
	ctx := context.Background()
	original, err := repo.ClaimDue(ctx)
	if err != nil || original == nil || len(original.MediaPaths) != 1 || original.MediaPaths[0] != "announcement/"+media.ID {
		t.Fatalf("worker original %+v: %v", original, err)
	}
	if err := repo.Succeeded(ctx, original.ID, "123", 123); err != nil {
		t.Fatal(err)
	}
	var job struct {
		ID     int64   `json:"id"`
		Source string  `json:"source_chat_id"`
		IDs    []int64 `json:"message_ids"`
	}
	if err := json.Unmarshal(call(bot, "POST", "/internal/bot/v1/reposts/claim", nil, 200), &job); err != nil {
		t.Fatal(err)
	}
	if job.Source != "@club" || len(job.IDs) != 1 || job.IDs[0] != 123 {
		t.Fatalf("unexpected forward: %+v", job)
	}
	if err := repo.RecoverInterruptedDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	call(bot, "POST", "/internal/bot/v1/reposts/claim", nil, 204)
	result := fmt.Sprintf("/internal/bot/v1/reposts/%d/result", job.ID)
	call(bot, "POST", result, []byte(`{"attempt":1,"status":"sent","message_ids":[456]}`), 200)
}
