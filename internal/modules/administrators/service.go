package administrators

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrForbidden = errors.New("administrator change forbidden")
	ErrNotFound  = errors.New("telegram identity not found")
)

type Administrator struct {
	TelegramUserID int64      `json:"telegram_user_id"`
	FullName       string     `json:"full_name"`
	DisplayName    string     `json:"display_name"`
	Username       string     `json:"username"`
	IsSuperadmin   bool       `json:"is_superadmin"`
	GrantedAt      *time.Time `json:"granted_at"`
}

type Service struct {
	pool    *pgxpool.Pool
	superID int64
}

func New(pool *pgxpool.Pool, superID int64) *Service {
	return &Service{pool: pool, superID: superID}
}

// Bootstrap imports the legacy list once, even if it is empty. Concurrent
// instances wait on the unique marker until the entire import commits.
func (s *Service) Bootstrap(ctx context.Context, legacy string) error {
	if s.superID <= 0 {
		return errors.New("missing superadmin telegram ID")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "INSERT INTO administrator_bootstrap DEFAULT VALUES ON CONFLICT DO NOTHING")
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			for _, value := range strings.Split(legacy, ",") {
				value = strings.TrimSpace(value)
				if value == "" {
					continue
				}
				id, err := strconv.ParseInt(value, 10, 64)
				if err != nil || id <= 0 || id >= 1<<52 {
					return errors.New("legacy administrators must be positive Telegram user IDs")
				}
				if s.IsSuperadmin(id) {
					continue
				}
				if err := change(ctx, tx, "system", "administrator_bootstrap", id, true); err != nil {
					return err
				}
			}
		}
		// Remove a promoted administrator's separate grant on every startup.
		// It must not reappear when the configured owner changes again.
		return change(ctx, tx, "system", "administrator_bootstrap", s.superID, false)
	})
}

func (s *Service) IsSuperadmin(id int64) bool {
	return id > 0 && id == s.superID
}

func (s *Service) IsAdmin(ctx context.Context, id int64) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	if s.IsSuperadmin(id) {
		return true, nil
	}
	var granted bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM administrators WHERE telegram_user_id=$1)", id).Scan(&granted)
	return granted, err
}

const effectiveAdmins = `WITH admins AS (
	SELECT $1::bigint AS telegram_user_id, true AS is_superadmin, NULL::timestamptz AS granted_at WHERE $1 > 0
	UNION ALL
	SELECT telegram_user_id, false, granted_at FROM administrators WHERE telegram_user_id <> $1
)`

func (s *Service) IDs(ctx context.Context) ([]int64, error) {
	return ids(ctx, s.pool, s.superID)
}

// IDsIn looks up recipients in the same transaction that enqueues their notices.
func IDsIn(ctx context.Context, tx pgx.Tx, superID int64) ([]int64, error) {
	return ids(ctx, tx, superID)
}

type queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func ids(ctx context.Context, db queryer, superID int64) ([]int64, error) {
	rows, err := db.Query(ctx, effectiveAdmins+`
		SELECT telegram_user_id FROM admins ORDER BY is_superadmin DESC, telegram_user_id`, superID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (s *Service) List(ctx context.Context) ([]Administrator, error) {
	rows, err := s.pool.Query(ctx, effectiveAdmins+`
		SELECT a.telegram_user_id, COALESCE(p.full_name,''), COALESCE(t.display_name,''),
		       COALESCE(t.username,''), a.is_superadmin, a.granted_at
		FROM admins a
		LEFT JOIN telegram_identities t ON t.telegram_user_id=a.telegram_user_id
		LEFT JOIN people p ON p.id=t.person_id
		ORDER BY a.is_superadmin DESC, a.telegram_user_id`, s.superID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Administrator])
}

func (s *Service) Set(ctx context.Context, actorID, targetID int64, grant bool) error {
	if !s.IsSuperadmin(actorID) || s.IsSuperadmin(targetID) {
		return ErrForbidden
	}
	if targetID <= 0 {
		return ErrNotFound
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if grant {
			var granted, known bool
			err := tx.QueryRow(ctx, `SELECT
				EXISTS(SELECT FROM administrators WHERE telegram_user_id=$1),
				EXISTS(SELECT FROM telegram_identities WHERE telegram_user_id=$1 FOR KEY SHARE)`,
				targetID).Scan(&granted, &known)
			if err != nil || granted {
				return err
			}
			if !known {
				return ErrNotFound
			}
		}
		return change(ctx, tx, "telegram_admin", strconv.FormatInt(actorID, 10), targetID, grant)
	})
}

func change(ctx context.Context, tx pgx.Tx, actorType, actorID string, targetID int64, grant bool) error {
	query, action := "DELETE FROM administrators WHERE telegram_user_id=$1", "administrator.revoke"
	if grant {
		query, action = "INSERT INTO administrators(telegram_user_id) VALUES($1) ON CONFLICT DO NOTHING", "administrator.grant"
	}
	tag, err := tx.Exec(ctx, query, targetID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log(actor_type,actor_id,action,object_type,object_id)
		VALUES($1,$2,$3,'administrator',$4)`, actorType, actorID, action, targetID)
	return err
}
