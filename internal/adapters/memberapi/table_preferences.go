package memberapi

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Only sortable keys may become defaults for a future list request. Column
// IDs are opaque so older and newer clients can share the same preferences.
var tableSortFields = map[string][]string{
	"admin_events":         {"id", "title", "starts_at", "status", "registrations", "attended"},
	"admin_participants":   {"person_id", "name", "telegram", "registered_at", "cancelled_at", "status", "attended", "needs_pass", "is_russian_citizen", "is_itmo_student"},
	"admin_people":         {"id", "name", "visits", "last_visit", "feedback_count", "is_itmo_student", "is_russian_citizen"},
	"admin_feedback":       {"id", "text", "event_title", "author_name", "created_at"},
	"admin_publications":   {"id", "text", "status", "created_at", "scheduled_at"},
	"admin_ai":             {"id", "title", "scheduled_for", "status", "publication_status", "attempts"},
	"admin_administrators": {"name", "username", "role", "granted_at"},
	"admin_santa":          {"id", "name", "status", "attendance", "gift", "recipient"},
	"member_events":        {"id", "title", "starts_at", "status", "personal_status"},
	"member_participants":  {"display_name", "username"},
}

var columnID = regexp.MustCompile("^[a-z][a-z0-9_]{0,63}$")

func validPreferences(table string, values map[string]any) bool {
	for key, value := range values {
		switch key {
		case "column_order":
			columns, ok := value.([]any)
			if !ok || len(columns) > 64 {
				return false
			}
			seen := make(map[string]bool, len(columns))
			for _, item := range columns {
				id, ok := item.(string)
				if !ok || !columnID.MatchString(id) || seen[id] {
					return false
				}
				seen[id] = true
			}
		case "visibility":
			columns, ok := value.(map[string]any)
			if !ok || len(columns) > 64 {
				return false
			}
			for id, visible := range columns {
				if _, ok := visible.(bool); !ok || !columnID.MatchString(id) {
					return false
				}
			}
		case "page_size":
			size, ok := value.(float64)
			if !ok || (size != 10 && size != 20 && size != 30) {
				return false
			}
		case "sorting":
			sort, ok := value.(map[string]any)
			field, _ := sort["field"].(string)
			if !ok || len(sort) != 2 || !slices.Contains(tableSortFields[table], field) ||
				(sort["order"] != "asc" && sort["order"] != "desc") {
				return false
			}
		case "compact_status":
			if _, ok := value.(bool); !ok || table != "admin_participants" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validTablePatch(table string, patch map[string]any) bool {
	if _, ok := tableSortFields[table]; !ok || len(patch) == 0 {
		return false
	}
	if reset, ok := patch["reset"]; ok {
		return reset == true && len(patch) == 1
	}
	for key, raw := range patch {
		values, ok := raw.(map[string]any)
		if !ok || (key != "changes" && key != "initial") || !validPreferences(table, values) {
			return false
		}
	}
	return true
}

func (h *Handler) tablePreferences(w http.ResponseWriter, r *http.Request) {
	var tables json.RawMessage
	err := h.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_object_agg(table_id, preferences), '{}'::jsonb)
        FROM table_preferences WHERE person_id=$1`, personID(r)).Scan(&tables)
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, 200, map[string]json.RawMessage{"tables": tables})
}

func (h *Handler) updateTablePreferences(w http.ResponseWriter, r *http.Request) {
	table := r.PathValue("table")
	var patch map[string]any
	if !decodeBody(w, r, &patch) {
		return
	}
	if !validTablePatch(table, patch) {
		writeError(w, 400, "invalid_request")
		return
	}
	ctx, user := r.Context(), personID(r)
	var result map[string]any
	tooMany := errors.New("too many visibility settings")
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		// Keep an empty row after reset. A later import on a second device
		// must never replace it with an old layout.
		_, err := tx.Exec(ctx, `INSERT INTO table_preferences(person_id,table_id,preferences)
			VALUES ($1,$2,COALESCE($3::jsonb,'{}')) ON CONFLICT DO NOTHING`, user, table, patch["initial"])
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT preferences FROM table_preferences
			WHERE person_id=$1 AND table_id=$2 FOR UPDATE`, user, table).Scan(&result); err != nil {
			return err
		}
		changes, _ := patch["changes"].(map[string]any)
		if patch["reset"] == true {
			result = map[string]any{}
		} else if len(changes) == 0 {
			return nil
		} else {
			// Different devices may toggle independent columns. Only an
			// explicit empty visibility map resets the entire selection.
			visible, _ := changes["visibility"].(map[string]any)
			if old, ok := result["visibility"].(map[string]any); ok && len(visible) > 0 {
				maps.Copy(old, visible)
				if len(old) > 64 {
					return tooMany
				}
				changes["visibility"] = old
			}
			maps.Copy(result, changes)
		}
		_, err = tx.Exec(ctx, `UPDATE table_preferences SET preferences=$3
			WHERE person_id=$1 AND table_id=$2`, user, table, result)
		return err
	})
	if errors.Is(err, tooMany) {
		writeError(w, 400, "invalid_request")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
