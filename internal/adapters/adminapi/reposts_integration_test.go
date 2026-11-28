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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/botapi"
	pg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/adapters/postgres"
	app "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/application"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/migrations"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/requestcontext"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

func TestRepostDeliveryLifecycle(t *testing.T) {
	ctx := context.Background()
	pool := managementSortTestPool(t)
	path := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(path, []byte(`{"telegram":[{"key":"club","name":"Club","chat_id":"@original"},{"key":"group","name":"Group","chat_id":"@group"},{"key":"club2","name":"Club2","chat_id":"@another"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TARGETS_PATH", path)
	repo := pg.NewRepository(pool)
	pubs := app.NewService(repo)
	admin := (&Management{Pool: pool, Publications: pubs}).Router(http.NotFoundHandler())
	bot := botapi.NewRouter(pool, nil, pubs)
	call := func(h http.Handler, method, path, body, key string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(requestcontext.WithAdministrator(req.Context(), telegramauth.Identity{TelegramID: 42}))
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
		}
		var result map[string]any
		if w.Code != 204 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	if _, err := pool.Exec(ctx, `INSERT INTO publications(id,creator_telegram_id,text) VALUES(1,42,'announce')`); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/admin/publications/1"
	call(admin, "PUT", base+"/settings", `{"target_keys":["club"],"delivery_mode":"forward","reposts":[{"target_key":"group"}]}`, "", 200)
	call(bot, "POST", "/internal/bot/v1/reposts/oops/result", `{}`, "", 400)
	call(admin, "PUT", base, `{"text":"Edited and still forwarding"}`, "", 200)
	saved := call(admin, "GET", base, "", "", 200)
	if len(saved["reposts"].([]any)) != 1 || len(saved["deliveries"].([]any)) != 1 {
		t.Fatal("content edit lost settings", saved)
	}
	if ok, err := pubs.Schedule(ctx, 1, time.Now().Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("schedule %v %v", ok, err)
	}
	call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 204)
	original, err := repo.ClaimDue(ctx)
	if err != nil || original == nil {
		t.Fatal(original, err)
	}
	if err := repo.Succeeded(ctx, original.ID, "10", 10, 11, 12); err != nil {
		t.Fatal(err)
	}
	job := call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 200)
	if fmt.Sprint(job["message_ids"]) != "[10 11 12]" || job["source_chat_id"] != "@original" {
		t.Fatal(job)
	}
	call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 204)
	resultPath := fmt.Sprintf("/internal/bot/v1/reposts/%.0f/result", job["id"])
	call(bot, "POST", "/internal/bot/v1/deliveries/recover", "", "", 200)
	call(bot, "POST", resultPath, `{"attempt":1,"status":"retry","reason":"Flood control","retry_seconds":30}`, "", 200)
	call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 204)
	if _, err = pool.Exec(ctx, `UPDATE publication_reposts SET retry_at=now()`); err != nil {
		t.Fatal(err)
	}
	retried := call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 200)
	if retried["attempts"] != float64(2) {
		t.Fatal(retried)
	}
	call(bot, "POST", resultPath, `{"attempt":1,"status":"sent","message_ids":[21,22,23]}`, "", 409)
	for range 2 {
		call(bot, "POST", resultPath, `{"attempt":2,"status":"sent","message_ids":[21,22,23]}`, "", 200)
	}
	detail := call(admin, "GET", base, "", "", 200)
	first := detail["reposts"].([]any)[0].(map[string]any)
	if first["url"] != "https://t.me/group/21" || first["status"] != "sent" {
		t.Fatal(first)
	}
	body := fmt.Sprintf(`{"source_delivery_id":%d,"target_key":"group"}`, original.ID)
	created := call(admin, "POST", base+"/reposts", body, "repeat", 200)
	again := call(admin, "POST", base+"/reposts", body, "repeat", 200)
	call(admin, "POST", base+"/reposts", fmt.Sprintf(`{"source_delivery_id":%d,"target_key":"club"}`, original.ID), "repeat", 409)
	if created["id"] != again["id"] {
		t.Fatal(created, again)
	}
	later := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	call(admin, "POST", base+"/reposts", fmt.Sprintf(`{"source_delivery_id":%d,"target_key":"club2","scheduled_at":%q}`, original.ID, later), "later", 200)
	second := call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 200)
	if second["id"] != created["id"] {
		t.Fatal(second)
	}
	call(bot, "POST", fmt.Sprintf("/internal/bot/v1/reposts/%.0f/result", second["id"]), `{"attempt":1,"status":"source_unavailable","reason":"Original deleted"}`, "", 200)
	queue := call(admin, "GET", "/api/v1/admin/publications/reposts", "", "", 200)
	if len(queue["items"].([]any)) != 2 {
		t.Fatal(queue)
	}
	call(admin, "PUT", fmt.Sprintf("%s/reposts/%.0f", base, created["id"]), `{"action":"schedule"}`, "", 200)
	if _, err = pool.Exec(ctx, `INSERT INTO events(title,starts_at,ends_at) VALUES('event',now()+interval '1 day',now()+interval '2 days'); INSERT INTO event_publication_references(event_id,provider,external_publication_id) SELECT id,'hikari_publishing','1' FROM events; UPDATE events SET status='cancelled',cancelled_at=now()`); err != nil {
		t.Fatal(err)
	}
	call(bot, "POST", "/internal/bot/v1/reposts/claim", "", "", 204)
	call(admin, "POST", base+"/reposts", body, "after-cancel", 409)
	detail = call(admin, "GET", base, "", "", 200)
	for _, row := range detail["reposts"].([]any) {
		r := row.(map[string]any)
		if r["status"] != "sent" && r["status"] != "cancelled" {
			t.Fatal(r)
		}
	}
}

func TestRepostDecisionAndLegacySources(t *testing.T) {
	pool := managementSortTestPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO publications(id,creator_telegram_id,text,status,scheduled_at) VALUES(1,42,'late','scheduled',now()-interval '1 hour');
INSERT INTO publication_deliveries(publication_id,target_key,target_name,destination,next_attempt_at) VALUES(1,'s','Source','@original',now());
    INSERT INTO publication_reposts(source_delivery_id,target_key,target_name,destination,scheduled_at)
    SELECT id,'dest','To','@target',now()-interval '10 minutes' FROM publication_deliveries;
    INSERT INTO publication_reposts(source_delivery_id,target_key,target_name,destination)
    SELECT id,'dest2','To2','@other' FROM publication_deliveries`); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewRepository(pool)
	delivery, err := repo.ClaimDue(ctx)
	if err != nil || delivery == nil {
		t.Fatal(delivery, err)
	}
	if err = repo.Succeeded(ctx, delivery.ID, "30"); err != nil {
		t.Fatal(err)
	}
	var unresolved int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM publication_reposts WHERE status='needs_decision'`).Scan(&unresolved); err != nil || unresolved != 2 {
		t.Fatalf("legacy result: %d, %v", unresolved, err)
	}
	if _, err = pool.Exec(ctx, `UPDATE publication_deliveries SET status='publishing' WHERE id=$1`, delivery.ID); err != nil {
		t.Fatal(err)
	}
	if err = repo.Succeeded(ctx, delivery.ID, "31", 31, 32); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE publication_reposts SET status='pending';UPDATE publication_deliveries SET status='publishing'; UPDATE publication_deliveries SET status='sent',published_at=now()`); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM publication_reposts WHERE status='needs_decision'`).Scan(&unresolved); err != nil || unresolved != 1 {
		t.Fatal("late original", unresolved, err)
	}
	bot := botapi.NewRouter(pool, nil, app.NewService(repo))
	claim := func(want int) map[string]any {
		req := httptest.NewRequest("POST", "/internal/bot/v1/reposts/claim", nil)
		res := httptest.NewRecorder()
		bot.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("claim: %d %s", res.Code, res.Body)
		}
		var job map[string]any
		if want == 200 {
			json.Unmarshal(res.Body.Bytes(), &job)
		}
		return job
	}
	claimed := claim(200)
	if _, err = pool.Exec(ctx, `UPDATE publication_reposts SET claimed_at=now()-interval '6 minutes',cancel_requested=true WHERE id=$1`, int64(claimed["id"].(float64))); err != nil {
		t.Fatal(err)
	}
	claim(204)
	var status string
	if err = pool.QueryRow(ctx, "SELECT status FROM publication_reposts WHERE id=$1", int64(claimed["id"].(float64))).Scan(&status); err != nil || status != "cancelled" {
		t.Fatal(status, err)
	}
}

// 000020 originally shipped to the local stand before the worker tracked album IDs.
func TestRepostUpgradeKeepsOnlyKnownForwardableOriginals(t *testing.T) {
	pool := managementSortTestPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO publications(id,creator_telegram_id,status,rich_message)
    VALUES(1,42,'sent','{"blocks":[]}'),(2,42,'sent',NULL);
    INSERT INTO events(title,starts_at,ends_at) VALUES('Event',now(),now()+interval '1 hour');
    INSERT INTO event_publication_references(event_id,provider,external_publication_id) SELECT id,'hikari_publishing','1' FROM events;
    INSERT INTO publication_deliveries(publication_id,target_key,target_name,destination,status,external_id,message_ids)
    VALUES(1,'r','R','@original','sent','41',ARRAY[41]),(2,'s','S','@other','sent','42',ARRAY[42]);
    DELETE FROM schema_migrations WHERE version='000023_repost_delivery_guards'`); err != nil {
		t.Fatal(err)
	}
	err := pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error { return migrations.Run(ctx, conn.Conn(), "../../../migrations") })
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, "SELECT publication_id,message_ids FROM publication_deliveries ORDER BY publication_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type source struct {
		ID       int64
		Messages []int64
	}
	sources, err := pgx.CollectRows(rows, pgx.RowToStructByPos[source])
	if err != nil || len(sources) != 2 || len(sources[0].Messages) != 0 || len(sources[1].Messages) != 1 {
		t.Fatal(sources, err)
	}
}
