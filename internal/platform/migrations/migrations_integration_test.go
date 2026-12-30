//go:build integration

package migrations

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func emptySchema(t *testing.T) (context.Context, *pgx.Conn, string) {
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

	schema := fmt.Sprintf("migration_test_%d", time.Now().UnixNano())
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") })
	if _, err = conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}

	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Clean(filepath.Join(workingDirectory, "..", "..", "..", "migrations"))
	return ctx, conn, directory
}

func TestRunAppliesAllMigrationsToAnEmptySchema(t *testing.T) {
	ctx, conn, directory := emptySchema(t)
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatalf("first migration run: %v", err)
	}
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatalf("idempotent migration run: %v", err)
	}

	var count int
	if err := conn.QueryRow(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 33 {
		t.Fatalf("applied migrations = %d, want 33", count)
	}

	for _, table := range []string{
		"administrators", "administrator_bootstrap", "table_preferences",
		"web_sessions", "web_login_attempts",
		"publications", "publication_media", "publication_deliveries",
		"publication_reposts", "event_templates", "event_schedule_templates", "announcement_media_objects",
		"ai_topic_settings", "ai_topic_jobs", "ai_topic_versions",
		"santa_seasons", "santa_participants", "santa_pairs", "santa_wish_drafts",
		"mascot_seasons", "mascot_entries", "mascot_images", "mascot_rounds",
		"mascot_candidates", "mascot_voters", "mascot_answers", "santa_season_visits", "mascot_season_visits",
	} {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("migration did not create table %q", table)
		}
	}

}

func migrateThrough(t *testing.T, ctx context.Context, conn *pgx.Conn, directory, lastVersion string) {
	t.Helper()
	previous := t.TempDir()
	files, err := filepath.Glob(filepath.Join(directory, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := filepath.Base(file)
		if strings.SplitN(name, "_", 2)[0] > lastVersion {
			continue
		}
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(previous, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Run(ctx, conn, previous); err != nil {
		t.Fatal(err)
	}
}

func TestWebSessionNamesUpgradePreservesExistingSessions(t *testing.T) {
	ctx, conn, directory := emptySchema(t)
	migrateThrough(t, ctx, conn, directory, "000030")
	if _, err := conn.Exec(ctx, `WITH person AS (INSERT INTO people DEFAULT VALUES RETURNING id),
		identity AS (INSERT INTO telegram_identities(person_id,telegram_user_id,display_name,last_seen_at)
			SELECT id,42,'Test Name',now() FROM person RETURNING telegram_user_id)
		INSERT INTO web_sessions(token_hash,csrf_hash,telegram_user_id)
			SELECT 'test-token','test-csrf',telegram_user_id FROM identity`); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatal(err)
	}
	var retained bool
	if err := conn.QueryRow(ctx, `SELECT first_name IS NULL AND last_name IS NULL AND expires_at>now()
		FROM web_sessions WHERE token_hash='test-token' AND csrf_hash='test-csrf' AND telegram_user_id=42`).Scan(&retained); err != nil || !retained {
		t.Fatal("existing session lost or renamed", err)
	}
}

func TestOrderedGiftUpgradePreservesKnownAnswersAndDescriptions(t *testing.T) {
	ctx, conn, directory := emptySchema(t)
	migrateThrough(t, ctx, conn, directory, "000016")
	if _, err := conn.Exec(ctx, "INSERT INTO santa_seasons DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	for _, gift := range []string{"ready", "will_be_ready", "not_ready", "unknown"} {
		if _, err := conn.Exec(ctx, `WITH person AS (INSERT INTO people DEFAULT VALUES RETURNING id)
			INSERT INTO santa_participants(season_id, person_id, wishes, gift, gift_description)
			SELECT 1, id, 'Tea', $1, 'Tea set' FROM person`, gift); err != nil {
			t.Fatal(err)
		}
	}
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatal(err)
	}
	var gifts []string
	var descriptionsKept bool
	if err := conn.QueryRow(ctx, `SELECT array_agg(gift ORDER BY person_id), bool_and(gift_description='Tea set')
		FROM santa_participants`).Scan(&gifts, &descriptionsKept); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gifts, []string{"ready", "unknown", "not_ready", "unknown"}) || !descriptionsKept {
		t.Fatalf("unexpected migrated gift data: %v, descriptions retained: %v", gifts, descriptionsKept)
	}
}

func legacyRunoff(t *testing.T) (context.Context, *pgx.Conn, string) {
	t.Helper()
	ctx, conn, directory := emptySchema(t)
	migrateThrough(t, ctx, conn, directory, "000024")
	_, err := conn.Exec(ctx, `
		INSERT INTO people(full_name) VALUES('Voter'),('Spectator');
		INSERT INTO mascot_seasons(phase,round) VALUES('readiness',2);
		INSERT INTO mascot_entries(season_id,person_id,name,description,approved)
			VALUES(1,1,'Hoshi','Star',true),(1,1,'Tsuki','Moon',true);
		INSERT INTO mascot_rounds(season_id,number,status) VALUES(1,1,'finished'),(1,2,'ready');
		INSERT INTO mascot_candidates VALUES(1,1,1),(1,1,2),(1,2,1),(1,2,2);
		INSERT INTO mascot_voters(season_id,round,person_id) VALUES(1,1,1),(1,1,2),(1,2,2);
		INSERT INTO mascot_answers VALUES(1,1,1,1,false);`)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, conn, directory
}

func TestOpenVotingUpgradeStartsPendingRunoffWithFirstRoundVoters(t *testing.T) {
	ctx, conn, directory := legacyRunoff(t)
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatal(err)
	}
	var phase, status string
	var voters []int64
	var savedSkip bool
	err := conn.QueryRow(ctx, `SELECT s.phase,r.status,
		ARRAY(SELECT person_id FROM mascot_voters WHERE season_id=s.id AND round=2 AND NOT excluded ORDER BY person_id),
		EXISTS(SELECT FROM mascot_answers WHERE season_id=s.id AND round=1 AND person_id=1 AND NOT liked)
		FROM mascot_seasons s JOIN mascot_rounds r ON (r.season_id,r.number)=(s.id,s.round) WHERE s.id=1`).
		Scan(&phase, &status, &voters, &savedSkip)
	if err != nil || phase != "voting" || status != "voting" || !slices.Equal(voters, []int64{1}) || !savedSkip {
		t.Fatalf("migrated runoff: phase=%s status=%s voters=%v skip retained=%t error=%v", phase, status, voters, savedSkip, err)
	}
}

func TestOpenVotingUpgradeCompletesRunoffWhenRemainingElectorateHasFinished(t *testing.T) {
	ctx, conn, directory := legacyRunoff(t)
	_, err := conn.Exec(ctx, `
		UPDATE mascot_seasons SET phase='voting' WHERE id=1;
		UPDATE mascot_rounds SET status='voting' WHERE season_id=1 AND number=2;
		INSERT INTO mascot_voters(season_id,round,person_id) VALUES(1,2,1);
		INSERT INTO mascot_answers VALUES(1,2,1,1,false),(1,2,1,2,false),(1,2,2,2,true);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, conn, directory); err != nil {
		t.Fatal(err)
	}
	var phase, status string
	var winner int64
	var answers int
	err = conn.QueryRow(ctx, `SELECT s.phase,r.status,s.winner_id,
		(SELECT count(*) FROM mascot_answers WHERE season_id=s.id AND round=s.round)
		FROM mascot_seasons s JOIN mascot_rounds r ON (r.season_id,r.number)=(s.id,s.round) WHERE s.id=1`).
		Scan(&phase, &status, &winner, &answers)
	if err != nil || phase != "results" || status != "finished" || winner != 2 || answers != 3 {
		t.Fatalf("runoff tally after upgrade: phase=%s status=%s winner=%d answers=%d error=%v", phase, status, winner, answers, err)
	}
}

func TestScheduleTemplateUpgradeDoesNotReuseDeletedSnapshotID(t *testing.T) {
	ctx, conn, directory := emptySchema(t)
	// Apply the old schema and the new one around real snapshots, including a
	// removed snapshot still potentially referenced by an administrator's tab.
	for _, version := range []string{"000022_event_templates", "000024_event_schedule_templates"} {
		if version == "000024_event_schedule_templates" {
			if _, err := conn.Exec(ctx, `INSERT INTO event_templates(name,title,duration_minutes,text,entities,request_key)
				VALUES('First','Old',60,'','[]','first'),('Removed','Old',60,'','[]','removed');
				DELETE FROM event_templates WHERE request_key='removed'`); err != nil {
				t.Fatal(err)
			}
		}
		sql, err := os.ReadFile(filepath.Join(directory, version+".up.sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	var id int64
	err := conn.QueryRow(ctx, `INSERT INTO event_schedule_templates(owner_telegram_id,name,weekday,start_time,end_time,request_key,initial_parameters)
		VALUES(42,'New',6,'17:00','19:00','new','{}') RETURNING id`).Scan(&id)
	if err != nil || id <= 2 {
		t.Fatalf("new template ID %d, expected above deleted ID 2: %v", id, err)
	}
}
