//go:build integration

package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/botapi"
	pg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/adapters/postgres"
	app "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/application"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/requestcontext"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

func TestAdministratorPrivatePublication(t *testing.T) {
	ctx := context.Background()
	pool := managementSortTestPool(t)
	repo := pg.NewRepository(pool)
	service := app.NewService(repo)
	admin := (&Management{Pool: pool, Publications: service}).Router(http.NotFoundHandler())
	bot := botapi.NewRouter(pool, nil, service)
	call := func(handler http.Handler, method, path, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(requestcontext.WithAdministrator(req.Context(), telegramauth.Identity{TelegramID: 42}))
		req.Header.Set("Idempotency-Key", "private-workflow")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	const drafts = "/internal/bot/v1/publications"
	var draft struct{ ID int64 }
	if err := json.Unmarshal(call(bot, "POST", drafts, `{"creator_id":39,"text":"Concept","entities":[{"type":"custom_emoji","offset":0,"length":1,"custom_emoji_id":"123"}]}`, 201), &draft); err != nil {
		t.Fatal(err)
	}
	botPath := fmt.Sprintf("%s/%d", drafts, draft.ID)
	adminPath := fmt.Sprintf("/api/v1/admin/publications/%d", draft.ID)
	checkDelivery := func(mode, destination string) {
		t.Helper()
		var got struct {
			Mode       string                         `json:"delivery_mode"`
			Deliveries []struct{ Destination string } `json:"deliveries"`
		}
		if err := json.Unmarshal(call(bot, "GET", botPath, "", 200), &got); err != nil || got.Mode != mode || len(got.Deliveries) != 1 || got.Deliveries[0].Destination != destination {
			t.Fatalf("draft %+v, %v", got, err)
		}
	}
	checkDelivery("admin_dm", "39")
	call(bot, "POST", botPath+"/schedule", fmt.Sprintf(`{"scheduled_at":%q}`, time.Now().UTC().Format(time.RFC3339)), 409)
	call(bot, "POST", botPath+"/targets/toggle", `{"key":"club","name":"Club","destination":"@club"}`, 409)
	checkDelivery("admin_dm", "39")
	call(bot, "PUT", botPath+"/delivery-mode", `{"delivery_mode":"separate","administrator_id":39}`, 200)
	call(bot, "POST", botPath+"/targets/toggle", `{"key":"club","name":"Club","destination":"@club"}`, 200)
	checkDelivery("separate", "@club")
	privateConfirmation := fmt.Sprintf(`{"scheduled_at":%q,"expected_delivery_mode":"admin_dm","administrator_id":39}`, time.Now().UTC().Format(time.RFC3339))
	call(bot, "POST", botPath+"/schedule", privateConfirmation, 409)
	call(bot, "PUT", botPath+"/delivery-mode", `{"delivery_mode":"admin_dm","administrator_id":77}`, 200)
	checkDelivery("admin_dm", "77")
	call(bot, "POST", botPath+"/schedule", privateConfirmation, 409)
	call(admin, "POST", adminPath+"/schedule", `{"expected_delivery_mode":"admin_dm"}`, 409)
	call(admin, "PUT", adminPath+"/settings", `{"delivery_mode":"admin_dm","target_keys":["club"]}`, 400)
	call(admin, "PUT", adminPath+"/settings", `{"delivery_mode":"admin_dm","target_keys":[],"reposts":[{"target_key":"club"}]}`, 400)
	start := time.Now().UTC().Add(24 * time.Hour)
	body := fmt.Sprintf(`{"delivery_mode":"admin_dm","target_keys":[],"event":{"title":"Private","starts_at":%q,"ends_at":%q}}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339))
	call(admin, "PUT", adminPath+"/settings", body, 200)
	checkDelivery("admin_dm", "42")
	call(admin, "POST", adminPath+"/schedule", `{"expected_delivery_mode":"admin_dm"}`, 200)
	call(bot, "PUT", botPath+"/delivery-mode", `{"delivery_mode":"separate","administrator_id":77}`, 409)
	d, err := repo.ClaimDue(ctx)
	if err != nil || d == nil || d.DeliveryMode != "admin_dm" || d.Destination != "42" || !d.EventEnabled || len(d.Entities) != 1 || d.Entities[0]["custom_emoji_id"] != "123" {
		t.Fatalf("claim: %+v %v", d, err)
	}
	if err = repo.Succeeded(ctx, d.ID, "123", 123); err != nil {
		t.Fatal(err)
	}
	var url *string
	if err = pool.QueryRow(ctx, "SELECT "+pg.AnnouncementLinkSQL+" FROM event_publication_references ref WHERE ref.external_publication_id=$1", fmt.Sprint(draft.ID)).Scan(&url); err != nil || url != nil {
		t.Fatalf("private announcement link %v %v", url, err)
	}
	targets := filepath.Join(t.TempDir(), "targets.json")
	if err = os.WriteFile(targets, []byte(`{"telegram":[{"key":"club","name":"Club","chat_id":"@club"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TARGETS_PATH", targets)
	call(admin, "POST", adminPath+"/reposts", fmt.Sprintf(`{"source_delivery_id":%d,"target_key":"club"}`, d.ID), 409)
	if extra, err := repo.ClaimDue(ctx); err != nil || extra != nil {
		t.Fatalf("extra delivery: %+v %v", extra, err)
	}

	// The local browser confirms delivery to the real Telegram author.
	local := (&Management{Pool: pool, Publications: service, LocalBrowser: true}).Router(http.NotFoundHandler())
	var localDraft struct{ ID int64 }
	if err := json.Unmarshal(call(bot, "POST", drafts, `{"creator_id":39,"text":"Local event"}`, 201), &localDraft); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/admin/publications/%d", localDraft.ID)
	call(local, "PUT", path+"/settings", `{"delivery_mode":"admin_dm","target_keys":[]}`, 200)
	localBotPath := fmt.Sprintf("%s/%d/delivery-mode", drafts, localDraft.ID)
	call(bot, "PUT", localBotPath, `{"delivery_mode":"admin_dm","administrator_id":77}`, 200)
	call(local, "POST", path+"/schedule", `{"expected_delivery_mode":"admin_dm"}`, 409)
	call(local, "PUT", path+"/settings", `{"delivery_mode":"admin_dm","target_keys":[]}`, 200)
	call(local, "POST", path+"/schedule", `{"expected_delivery_mode":"admin_dm"}`, 200)
	d, err = repo.ClaimDue(ctx)
	if err != nil || d == nil || d.PublicationID != localDraft.ID || d.Destination != "39" {
		t.Fatalf("local delivery %+v, %v", d, err)
	}

	if err := json.Unmarshal(call(bot, "POST", drafts, `{"creator_id":42,"text":"Synthetic draft"}`, 201), &localDraft); err != nil {
		t.Fatal(err)
	}
	path = fmt.Sprintf("/api/v1/admin/publications/%d", localDraft.ID)
	call(local, "PUT", path+"/settings", `{"delivery_mode":"admin_dm","target_keys":[]}`, 409)
	call(local, "POST", path+"/schedule", `{"expected_delivery_mode":"admin_dm"}`, 409)
}
