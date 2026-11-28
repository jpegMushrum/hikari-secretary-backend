//go:build integration

package publicationmedia

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/migrations"
)

func TestAnnouncementMigrationAndTrialRestore(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	endpoint := os.Getenv("TEST_ANNOUNCEMENT_S3_ENDPOINT")
	if endpoint == "" || dsn == "" {
		t.Skip("requires TEST_DATABASE_URL and TEST_ANNOUNCEMENT_S3_ENDPOINT")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	schema := fmt.Sprintf("announcement_test_%d", time.Now().UnixNano())
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err = db.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	if _, err = db.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	if err = migrations.Run(ctx, db, "../../../migrations"); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	t.Setenv("APP_ENV", "development")
	t.Setenv("ANNOUNCEMENT_S3_ENDPOINT", endpoint)
	t.Setenv("ANNOUNCEMENT_S3_BUCKET", os.Getenv("TEST_ANNOUNCEMENT_S3_BUCKET"))
	t.Setenv("ANNOUNCEMENT_S3_PREFIX", schema)
	t.Setenv("ANNOUNCEMENT_S3_REGION", "us-east-1")
	t.Setenv("ANNOUNCEMENT_S3_ACCESS_KEY_ID", "local")
	t.Setenv("ANNOUNCEMENT_S3_SECRET_ACCESS_KEY", "local")
	store, err := Storage()
	if err != nil || store == nil {
		t.Fatalf("open s3mock store: %v", err)
	}
	dir := t.TempDir()
	t.Setenv("ADMIN_MEDIA_DIR", dir)
	picture := image.NewRGBA(image.Rect(0, 0, 2, 2))
	picture.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err = png.Encode(&buf, picture); err != nil {
		t.Fatal(err)
	}
	key := digest(buf.Bytes())
	defer store.Delete(ctx, key)
	source := filepath.Join(dir, "legacy.png")
	if err = os.WriteFile(source, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"WITH p AS (INSERT INTO publications(creator_telegram_id) VALUES(1) RETURNING id) INSERT INTO publication_media(publication_id,position,path) SELECT id,0,$1 FROM p",
		"WITH t AS (INSERT INTO event_templates(name,title,duration_minutes,text,entities,request_key) VALUES('test','test',30,'test','[]','example') RETURNING id) INSERT INTO event_template_media(template_id,position,path) SELECT id,0,$1 FROM t",
	} {
		if _, err = pool.Exec(ctx, query, source); err != nil {
			t.Fatal(err)
		}
	}
	upload := httptest.NewRecorder()
	Upload(upload, httptest.NewRequest("POST", "/media", bytes.NewReader(buf.Bytes())), pool, true)
	if upload.Code != 201 || !bytes.Contains(upload.Body.Bytes(), []byte(Prefix+key[:32]+".png")) {
		t.Fatalf("upload failed: %d %s", upload.Code, upload.Body.String())
	}
	for i := 0; i < 2; i++ {
		if _, err = Archive(ctx, pool, "migrate", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"publication_media", "event_template_media"} {
		var ref string
		if err = pool.QueryRow(ctx, "SELECT path FROM "+table).Scan(&ref); err != nil || ref != Prefix+key[:32]+".png" {
			t.Fatalf("bad migrated %s ref: %q %v", table, ref, err)
		}
		w := httptest.NewRecorder()
		Serve(w, httptest.NewRequest("GET", "/", nil), pool, ref)
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), buf.Bytes()) || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("private preview failed: %d", w.Code)
		}
	}
	original, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(original, buf.Bytes()) {
		t.Fatal("original was modified")
	}
	restore := t.TempDir()
	if _, err = Archive(ctx, pool, "restore", restore); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(filepath.Join(restore, key[:32]+".png"))
	if err != nil || !bytes.Equal(original, restored) {
		t.Fatal("trial restore differs")
	}
	// Corrupt the object while retaining a valid image signature and original bytes in the local volume.
	if err = store.Put(ctx, key, append(buf.Bytes(), 1), "image/png"); err != nil {
		t.Fatal(err)
	}
	if _, err = Archive(ctx, pool, "verify", ""); err == nil {
		t.Fatal("unexpected verification success for a corrupt object")
	}
}
