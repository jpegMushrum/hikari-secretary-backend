package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/domain"
)

const templateFields = "id, name, weekday, start_time, end_time, revision"

type weeklySchedule struct {
	Name      string `json:"name"`
	Weekday   int    `json:"weekday"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

type templateInfo struct {
	weeklySchedule
	ID       int64 `json:"id"`
	Revision int64 `json:"revision"`
}

type templateInput struct {
	weeklySchedule
	RequestKey string `json:"request_key"`
}

type templateUpdate struct {
	weeklySchedule
	Revision int64 `json:"revision"`
}

func (h *Management) mountEventTemplates(mux *http.ServeMux) {
	const path = "/api/v1/admin/event-templates"
	mux.HandleFunc("GET "+path, h.listEventTemplates)
	mux.HandleFunc("POST "+path, h.createEventTemplate)
	mux.HandleFunc("PUT "+path+"/{id}", h.updateEventTemplate)
	mux.HandleFunc("POST "+path+"/{id}/delete", h.deleteEventTemplate)
	mux.HandleFunc("POST "+path+"/{id}/apply", h.applyEventTemplate)
}

func scanTemplate(row pgx.Row) (templateInfo, error) {
	var t templateInfo
	err := row.Scan(&t.ID, &t.Name, &t.Weekday, &t.StartTime, &t.EndTime, &t.Revision)
	return t, err
}

func (h *Management) listEventTemplates(w http.ResponseWriter, r *http.Request) {
	rows, err := h.Pool.Query(r.Context(), "SELECT "+templateFields+" FROM event_schedule_templates WHERE owner_telegram_id=$1 AND NOT deleted ORDER BY name,id", administratorID(r))
	if err != nil {
		managementError(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (templateInfo, error) { return scanTemplate(row) })
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (t weeklySchedule) valid() bool {
	_, startErr := time.Parse("15:04", t.StartTime)
	_, endErr := time.Parse("15:04", t.EndTime)
	return t.Name != "" && utf8.RuneCountInString(t.Name) <= 160 && t.Weekday >= 1 && t.Weekday <= 7 &&
		len(t.StartTime) == 5 && len(t.EndTime) == 5 && startErr == nil && endErr == nil && t.StartTime != t.EndTime
}

func readOwnedTemplate(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, owner, id, revision int64, lock bool) (templateInfo, error) {
	query := "SELECT " + templateFields + " FROM event_schedule_templates WHERE owner_telegram_id=$1 AND id=$2 AND NOT deleted"
	if lock {
		query += " FOR UPDATE"
	}
	item, err := scanTemplate(db.QueryRow(ctx, query, owner, id))
	if err == nil && revision != item.Revision {
		err = domain.ErrInvalidState
	}
	return item, err
}

func recordTemplateChange(ctx context.Context, tx pgx.Tx, actor, id int64, action string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_log(actor_type,actor_id,action,object_type,object_id)
		VALUES('telegram_admin',$1,$2,'event_schedule_template',$3)`, strconv.FormatInt(actor, 10), action, id)
	return err
}

func createSchedule(ctx context.Context, tx pgx.Tx, owner int64, input templateInput) (templateInfo, error) {
	parameters, err := json.Marshal(input.weeklySchedule)
	if err != nil {
		return templateInfo{}, err
	}
	item, err := scanTemplate(tx.QueryRow(ctx, `INSERT INTO event_schedule_templates
		(owner_telegram_id, name, weekday, start_time, end_time, request_key, initial_parameters)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb) ON CONFLICT(owner_telegram_id, request_key) DO NOTHING RETURNING `+templateFields,
		owner, input.Name, input.Weekday, input.StartTime, input.EndTime, input.RequestKey, string(parameters)))
	if errors.Is(err, pgx.ErrNoRows) {
		item, err = scanTemplate(tx.QueryRow(ctx, "SELECT "+templateFields+" FROM event_schedule_templates WHERE owner_telegram_id=$1 AND request_key=$2 AND initial_parameters=$3::jsonb AND NOT deleted", owner, input.RequestKey, string(parameters)))
		if errors.Is(err, pgx.ErrNoRows) {
			err = domain.ErrInvalidState
		}
		return item, err
	}
	if err == nil {
		err = recordTemplateChange(ctx, tx, owner, item.ID, "event_schedule_template.created")
	}
	return item, err
}

func (h *Management) createEventTemplate(w http.ResponseWriter, r *http.Request) {
	var input templateInput
	if !decodeBody(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if !input.valid() || strings.TrimSpace(input.RequestKey) == "" || len(input.RequestKey) > 128 {
		writeError(w, 400, "invalid_request")
		return
	}
	ctx, owner := r.Context(), administratorID(r)
	var item templateInfo
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		var err error
		item, err = createSchedule(ctx, tx, owner, input)
		return err
	})
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

func (h *Management) updateEventTemplate(w http.ResponseWriter, r *http.Request) {
	var input templateUpdate
	if !decodeBody(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	id, ok := pathID(r)
	if !ok || input.Revision < 1 || !input.valid() {
		writeError(w, 400, "invalid_request")
		return
	}
	ctx, owner := r.Context(), administratorID(r)
	var item templateInfo
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		var err error
		if _, err = readOwnedTemplate(ctx, tx, owner, id, input.Revision, true); err != nil {
			return err
		}
		item, err = scanTemplate(tx.QueryRow(ctx, `UPDATE event_schedule_templates SET name=$3,weekday=$4,start_time=$5,end_time=$6,revision=revision+1
			WHERE owner_telegram_id=$1 AND id=$2 RETURNING `+templateFields, owner, id, input.Name, input.Weekday, input.StartTime, input.EndTime))
		if err != nil {
			return err
		}
		return recordTemplateChange(ctx, tx, owner, id, "event_schedule_template.updated")
	})
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

func templateRevision(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	var body struct {
		Revision int64 `json:"revision"`
	}
	if !decodeBody(w, r, &body) {
		return 0, 0, false
	}
	id, ok := pathID(r)
	if !ok || body.Revision < 1 {
		writeError(w, 400, "invalid_request")
		return 0, 0, false
	}
	return id, body.Revision, true
}

func (h *Management) deleteEventTemplate(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := templateRevision(w, r)
	if !ok {
		return
	}
	ctx, owner := r.Context(), administratorID(r)
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := readOwnedTemplate(ctx, tx, owner, id, revision, true); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE event_schedule_templates SET deleted=true,revision=revision+1 WHERE owner_telegram_id=$1 AND id=$2", owner, id); err != nil {
			return err
		}
		return recordTemplateChange(ctx, tx, owner, id, "event_schedule_template.deleted")
	})
	if err != nil {
		managementError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type scheduledOccurrence struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

func (t weeklySchedule) nextOccurrence(now time.Time) (scheduledOccurrence, error) {
	startClock, err := time.Parse("15:04", t.StartTime)
	if err != nil {
		return scheduledOccurrence{}, err
	}
	endClock, err := time.Parse("15:04", t.EndTime)
	if err != nil {
		return scheduledOccurrence{}, err
	}
	loc := time.FixedZone("MSK", 3*3600)
	today := now.In(loc)
	days := (t.Weekday - int(today.Weekday()) + 7) % 7
	start := time.Date(today.Year(), today.Month(), today.Day()+days, startClock.Hour(), startClock.Minute(), 0, 0, loc)
	if !start.After(now) {
		start = start.AddDate(0, 0, 7)
	}
	end := time.Date(start.Year(), start.Month(), start.Day(), endClock.Hour(), endClock.Minute(), 0, 0, loc)
	if end.Before(start) {
		end = end.AddDate(0, 0, 1)
	}
	return scheduledOccurrence{start, end}, nil
}

func (h *Management) applyEventTemplate(w http.ResponseWriter, r *http.Request) {
	id, revision, ok := templateRevision(w, r)
	if !ok {
		return
	}
	item, err := readOwnedTemplate(r.Context(), h.Pool, administratorID(r), id, revision, false)
	if err != nil {
		managementError(w, err)
		return
	}
	occurrence, err := item.nextOccurrence(time.Now())
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, occurrence)
}
