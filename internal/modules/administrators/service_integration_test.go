//go:build integration

package administrators

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/migrations"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	schema := fmt.Sprintf("administrators_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Run(ctx, conn, "../../../migrations"); err != nil {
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
	t.Cleanup(pool.Close)
	return pool
}

func checkIDs(t *testing.T, s *Service, want ...int64) {
	t.Helper()
	got, err := s.IDs(t.Context())
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("administrator IDs = %v, %v, want %v", got, err, want)
	}
}

func TestBootstrapIsOnceOnlyAndDoesNotRestorePrivileges(t *testing.T) {
	ctx, pool := t.Context(), testPool(t)
	const owner = 5000000000
	s := New(pool, owner)
	results := make(chan error, 2)
	for _, id := range []int64{10, 20} {
		go func() {
			results <- s.Bootstrap(ctx, fmt.Sprintf("%d, %d", owner, id))
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0] != (Administrator{TelegramUserID: owner, IsSuperadmin: true}) ||
		list[1].IsSuperadmin || list[1].GrantedAt == nil || list[1].DisplayName != "" {
		t.Fatalf("expected owner and one imported administrator without profile, got %+v, %v", list, err)
	}
	id := list[1].TelegramUserID
	if id != 10 && id != 20 {
		t.Fatalf("unexpected imported ID %d", id)
	}
	if err := s.Set(ctx, owner, id, true); err != nil {
		t.Fatal("repeat grant to imported administrator", err)
	}
	if err := s.Set(ctx, owner, id, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, fmt.Sprintf("%d, 30", id)); err != nil {
		t.Fatal(err)
	}
	checkIDs(t, s, owner)
	if err := s.Set(ctx, owner, id, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("regrant without identity = %v", err)
	}
}

func TestLegacyListValidatedOnlyOnFirstImport(t *testing.T) {
	ctx := t.Context()
	s := New(testPool(t), 42)
	for _, invalid := range []string{"1,admin", "0", "-1", "9007199254740993"} {
		if err := s.Bootstrap(ctx, invalid); err == nil {
			t.Fatal("invalid import accepted")
		}
		checkIDs(t, s, 42)
	}
	if err := s.Bootstrap(ctx, "1, 1, ,42"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, "invalid"); err != nil {
		t.Fatal(err)
	}
	checkIDs(t, s, 42, 1)
}

func TestGrantsRequireIdentityAndAuditRealChanges(t *testing.T) {
	ctx, pool := t.Context(), testPool(t)
	s := New(pool, 42)
	if err := s.Bootstrap(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, "10"); err != nil {
		t.Fatal(err)
	}
	checkIDs(t, s, 42)
	if _, err := pool.Exec(ctx, `WITH person AS (INSERT INTO people(full_name) VALUES('Full Name') RETURNING id)
		INSERT INTO telegram_identities(person_id,telegram_user_id,display_name,username,last_seen_at)
		SELECT id,10,'Display','test_user',now() FROM person`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Set(ctx, 42, 10, true); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[1].FullName != "Full Name" || list[1].DisplayName != "Display" ||
		list[1].Username != "test_user" || list[1].GrantedAt == nil {
		t.Fatalf("expected a grant with identity information, got %+v, %v", list, err)
	}
	if ok, err := s.IsAdmin(ctx, 10); err != nil || !ok || s.IsSuperadmin(10) {
		t.Fatalf("additional administrator access = %t, %v", ok, err)
	}
	if err := s.Set(ctx, 10, 20, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("grant by additional administrator = %v", err)
	}
	for range 2 {
		if err := s.Set(ctx, 42, 10, false); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.IsAdmin(ctx, 10); err != nil || ok {
		t.Fatalf("revoked access = %t, %v", ok, err)
	}
	var audit []string
	err = pool.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM audit_log
		WHERE actor_type='telegram_admin' AND actor_id='42' AND object_type='administrator' AND object_id=10`).Scan(&audit)
	if err != nil || !slices.Equal(audit, []string{"administrator.grant", "administrator.revoke"}) {
		t.Fatalf("audit actions = %v, %v", audit, err)
	}
}

func TestOwnerRotationRemovesPriorGrant(t *testing.T) {
	ctx, pool := t.Context(), testPool(t)
	for _, owner := range []int64{42, 11, 12} {
		s := New(pool, owner)
		if err := s.Bootstrap(ctx, "42, 11"); err != nil {
			t.Fatal(err)
		}
		if owner == 42 {
			checkIDs(t, s, 42, 11)
		} else {
			checkIDs(t, s, owner)
		}
	}
}

func TestAuditFailureRollsBackImportMarkerAndRoleChanges(t *testing.T) {
	ctx, pool := t.Context(), testPool(t)
	s := New(pool, 42)
	legacy := "10"
	if _, err := pool.Exec(ctx, "ALTER TABLE audit_log ADD CONSTRAINT reject_audit CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, legacy); err == nil {
		t.Fatal("import succeeded without audit")
	}
	checkIDs(t, s, 42)
	if _, err := pool.Exec(ctx, "ALTER TABLE audit_log DROP CONSTRAINT reject_audit"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	checkIDs(t, s, 42, 10)
	if _, err := pool.Exec(ctx, "ALTER TABLE audit_log ADD CONSTRAINT reject_audit CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, 42, 10, false); err == nil {
		t.Fatal("revocation succeeded without audit")
	}
	checkIDs(t, s, 42, 10)
}
