package publicationmedia

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/objectstore"
)

const Prefix = "announcement/"
const MaxBytes = 10 << 20

var ValidID = regexp.MustCompile(`^[0-9a-f]{32}\.(jpg|png)$`)
var ErrInvalidImage = errors.New("invalid image")

func Storage() (*objectstore.Store, error) { return objectstore.FromEnv("ANNOUNCEMENT_S3_") }

func imageType(data []byte) (string, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || len(data) > MaxBytes || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)+int64(cfg.Height) > 10000 || cfg.Width > 20*cfg.Height || cfg.Height > 20*cfg.Width {
		return "", "", ErrInvalidImage
	}
	suffix := ".jpg"
	if format == "png" {
		suffix = ".png"
	} else if format != "jpeg" {
		return "", "", ErrInvalidImage
	}
	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return "", "", ErrInvalidImage
	}
	return "image/" + format, suffix, nil
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func save(ctx context.Context, pool *pgxpool.Pool, store *objectstore.Store, data []byte) (id, mime string, err error) {
	mime, suffix, err := imageType(data)
	if err != nil {
		return "", "", err
	}
	if store == nil {
		key := make([]byte, 16)
		if _, err = rand.Read(key); err != nil {
			return "", "", err
		}
		id = hex.EncodeToString(key) + suffix
		if err = os.MkdirAll(Directory(), 0750); err != nil {
			return "", "", err
		}
		err = os.WriteFile(filepath.Join(Directory(), id), data, 0640)
		return id, mime, err
	}
	key := digest(data)
	id = key[:32] + suffix
	if err = store.Put(ctx, key, data, mime); err != nil {
		return "", "", err
	}
	tag, err := pool.Exec(ctx, `INSERT INTO announcement_media_objects(id,object_key,byte_size,content_type)
        VALUES ($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET byte_size=EXCLUDED.byte_size
        WHERE announcement_media_objects.object_key=EXCLUDED.object_key`, id, key, len(data), mime)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("media identifier collision")
	}
	return id, mime, err
}

func readObject(ctx context.Context, pool *pgxpool.Pool, store *objectstore.Store, id string) ([]byte, string, error) {
	var key, mime string
	var size int
	if err := pool.QueryRow(ctx, `SELECT object_key,byte_size,content_type FROM announcement_media_objects WHERE id=$1`, id).Scan(&key, &size, &mime); err != nil {
		return nil, "", err
	}
	data, actual, err := store.Get(ctx, key, MaxBytes)
	if err != nil {
		return nil, "", err
	}
	if len(data) != size || actual != mime || digest(data) != key {
		return nil, "", errors.New("announcement media integrity check failed")
	}
	return data, mime, nil
}

// UploadedPath resolves both object-backed uploads and local uploads made before S3 was enabled.
func UploadedPath(ctx context.Context, pool *pgxpool.Pool, id string) (string, error) {
	if !ValidID.MatchString(id) {
		return "", os.ErrNotExist
	}
	store, err := Storage()
	if err != nil {
		return "", err
	}
	if store != nil {
		var exists bool
		if err = pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM announcement_media_objects WHERE id=$1)", id).Scan(&exists); err != nil {
			return "", err
		}
		if exists {
			return Prefix + id, nil
		}
	}
	if _, err := localPath(filepath.Join(Directory(), id)); err != nil {
		return "", err
	}
	return Prefix + id, nil
}

func Upload(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, bot bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBytes))
	if err != nil {
		mediaError(w, 413, "media_too_large")
		return
	}
	store, err := Storage()
	if err != nil {
		mediaError(w, 500, "media_unavailable")
		return
	}
	id, mime, err := save(r.Context(), pool, store, data)
	if errors.Is(err, ErrInvalidImage) {
		mediaError(w, 400, "invalid_image")
		return
	}
	if err != nil {
		mediaError(w, 503, "media_unavailable")
		return
	}
	result := map[string]any{"id": id, "size": len(data), "content_type": mime}
	if bot {
		// Always use the authenticated backend read, including on local-only installations.
		result["path"] = Prefix + id
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(result)
}

func Serve(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, ref string) {
	id, object := strings.CutPrefix(ref, Prefix)
	if !object {
		ServeFile(w, r, ref)
		return
	}
	if !ValidID.MatchString(id) {
		notFound(w)
		return
	}
	store, err := Storage()
	if err != nil {
		mediaError(w, 503, "media_unavailable")
		return
	}
	if store != nil {
		data, mime, err := readObject(r.Context(), pool, store, id)
		if err == nil {
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeContent(w, r, id, time.Time{}, bytes.NewReader(data))
			return
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			mediaError(w, 503, "media_unavailable")
			return
		}
	}
	ServeFile(w, r, filepath.Join(Directory(), id))
}
func mediaError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
