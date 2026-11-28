// Package mascotmedia stores anonymous contest images in a private S3 prefix.
package mascotmedia

import (
	"context"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/objectstore"
)

type Store struct{ *objectstore.Store }

func FromEnv() (*Store, error) {
	store, err := objectstore.FromEnv("MASCOT_S3_")
	if err != nil || store == nil {
		return nil, err
	}
	return &Store{store}, nil
}

func (s *Store) Get(ctx context.Context, key string) ([]byte, string, error) {
	return s.Store.Get(ctx, key, MaxBytes)
}
