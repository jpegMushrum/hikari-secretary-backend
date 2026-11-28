package publicationmedia

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/objectstore"
)

// Archive reads the references from the current (or restored) database.
// Migrate retains original files and changes references only after verified read-back.
func Archive(ctx context.Context, pool *pgxpool.Pool, mode, directory string) (int, error) {
	if mode != "migrate" && mode != "verify" && mode != "restore" {
		return 0, errors.New("expected migrate, verify or restore")
	}
	if mode == "restore" {
		if directory == "" {
			return 0, errors.New("restore requires a directory")
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			return 0, err
		}
	}
	store, err := Storage()
	if err != nil {
		return 0, err
	}
	if store == nil {
		return 0, errors.New("announcement S3 bucket required")
	}
	rows, err := pool.Query(ctx, `SELECT path FROM publication_media
        UNION SELECT path FROM event_template_media
        UNION SELECT 'announcement/' || id FROM announcement_media_objects ORDER BY 1`)
	if err != nil {
		return 0, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	checked := 0
	var result error
	for _, ref := range refs {
		err = archiveReference(ctx, pool, store, mode, directory, ref)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("reference %q: %w", ref, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		checked++
	}
	return checked, result
}

func archiveReference(ctx context.Context, pool *pgxpool.Pool, store *objectstore.Store, mode, directory, ref string) error {
	id, canonical := strings.CutPrefix(ref, Prefix)
	if canonical {
		if !ValidID.MatchString(id) {
			return errors.New("invalid media reference")
		}
		data, _, err := readObject(ctx, pool, store, id)
		if err == nil {
			if mode == "restore" {
				return restoreFile(directory, id, data)
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if mode != "migrate" {
		return errors.New("legacy attachment requires migration")
	}
	local := ref
	if canonical {
		local = filepath.Join(Directory(), id)
	}
	local, err := localPath(local)
	if err != nil {
		return err
	}
	file, err := os.Open(local)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return err
	}
	id, _, err = save(ctx, pool, store, data)
	if err != nil {
		return err
	}
	downloaded, _, err := readObject(ctx, pool, store, id)
	if err != nil {
		return err
	}
	if !bytes.Equal(downloaded, data) {
		return errors.New("restored bytes differ from source")
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE publication_media,event_template_media IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE publication_media SET path=$1 WHERE path=$2", Prefix+id, ref); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE event_template_media SET path=$1 WHERE path=$2", Prefix+id, ref)
		return err
	})
}

func restoreFile(dir, id string, data []byte) error {
	path := filepath.Join(dir, id)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
			return errors.New("conflicting restore file")
		}
		existing, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(existing, data) {
			return errors.New("conflicting restore file")
		}
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err = errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}
