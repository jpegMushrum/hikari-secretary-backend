package adminapi

import (
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	pg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/adapters/postgres"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/domain"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type repostSpec struct {
	TargetKey   string     `json:"target_key"`
	ScheduledAt *time.Time `json:"scheduled_at"`
}

func lookupRepostTarget(targets []domain.Target, key string) (domain.Target, bool) {
	for _, t := range targets {
		if t.Key == key {
			return t, true
		}
	}
	return domain.Target{}, false
}
func (h *Management) readReposts(r *http.Request, publicationID int64) ([]map[string]any, error) {
	items, err := h.queryRows(r, `SELECT r.id,d.publication_id,r.source_delivery_id,r.target_key,r.target_name,r.scheduled_at,r.status,r.last_error,r.sent_at,r.attempts,r.destination,r.message_thread_id,r.message_ids[1]::text AS message_id,COALESCE(e.title,left(p.text,80),'') AS title
 FROM publication_reposts r JOIN publication_deliveries d ON d.id=r.source_delivery_id JOIN publications p ON p.id=d.publication_id
 LEFT JOIN LATERAL(SELECT e.title FROM event_publication_references ref JOIN events e ON e.id=ref.event_id WHERE ref.external_publication_id=p.id::text LIMIT 1)e ON true
 WHERE ($1::bigint<>0 AND d.publication_id=$1) OR ($1=0 AND p.status<>'draft' AND r.status IN ('pending','retry','publishing','needs_decision'))
 ORDER BY r.scheduled_at NULLS FIRST,r.id`, publicationID)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		dest, _ := item["destination"].(string)
		msg, _ := item["message_id"].(string)
		var thread *int64
		if value, ok := item["message_thread_id"].(int64); ok {
			thread = &value
		}
		item["url"] = pg.TelegramMessageLink(dest, thread, &msg)
		delete(item, "message_id")
		delete(item, "destination")
		delete(item, "message_thread_id")
	}
	return items, nil
}
func (h *Management) listReposts(w http.ResponseWriter, r *http.Request) {
	items, err := h.readReposts(r, 0)
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// Lock the event before modifying its jobs. A concurrent cancellation either sees
// the newly committed job in its trigger or makes this check reject the action.
func lockRepostPublication(r *http.Request, tx pgx.Tx, id int64) error {
	var inactive bool
	rows, err := tx.Query(r.Context(), `SELECT e.status='cancelled' FROM event_publication_references ref JOIN events e ON ref.event_id=e.id WHERE ref.external_publication_id=$1 FOR SHARE OF e`, strconv.FormatInt(id, 10))
	if err != nil {
		return err
	}
	for rows.Next() {
		var cancelled bool
		if err = rows.Scan(&cancelled); err != nil {
			rows.Close()
			return err
		}
		inactive = inactive || cancelled
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	var status, mode string
	if err = tx.QueryRow(r.Context(), `SELECT status,delivery_mode FROM publications WHERE id=$1 FOR SHARE`, id).Scan(&status, &mode); err != nil {
		return err
	}
	if inactive || mode == domain.AdminDM || status == "draft" || status == "cancelled" {
		return domain.ErrInvalidState
	}
	return nil
}
func (h *Management) addRepost(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if !ok || len(key) == 0 || len(key) > 128 {
		writeError(w, 400, "invalid_request")
		return
	}
	var body struct {
		repostSpec
		Source int64 `json:"source_delivery_id"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Source < 1 {
		writeError(w, 400, "invalid_request")
		return
	}
	targets, err := configuredTargets()
	if err != nil {
		managementError(w, err)
		return
	}
	target, ok := lookupRepostTarget(targets, body.TargetKey)
	if !ok {
		writeError(w, 400, "invalid_target")
		return
	}
	tx, err := h.Pool.Begin(r.Context())
	if err != nil {
		managementError(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err = lockRepostPublication(r, tx, id); err != nil {
		managementError(w, err)
		return
	}
	requestKey := fmt.Sprintf("%d/%d/%s", administratorID(r), id, key)
	// Serialize retries of this command even if they carry different parameters.
	if _, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,19822))`, requestKey); err != nil {
		managementError(w, err)
		return
	}
	var repostID int64
	var matches bool
	const signature = `jsonb_build_array($2::bigint,$3::text,$4::timestamptz)`
	err = tx.QueryRow(r.Context(), `SELECT id,request_payload=`+signature+` FROM publication_reposts WHERE request_key=$1`, requestKey, body.Source, target.Key, body.ScheduledAt).Scan(&repostID, &matches)
	if err == nil && !matches {
		writeError(w, 409, "idempotency_conflict")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if body.ScheduledAt != nil && !body.ScheduledAt.After(time.Now()) {
			writeError(w, 400, "invalid_request")
			return
		}
		err = tx.QueryRow(r.Context(), `INSERT INTO publication_reposts(source_delivery_id,target_key,target_name,destination,message_thread_id,scheduled_at,request_key,request_payload)
 SELECT id,$3,$4,$5,$6,$7,$8,jsonb_build_array($2::bigint,$3::text,$7::timestamptz) FROM publication_deliveries WHERE id=$2 AND publication_id=$1 AND status='sent' AND cardinality(message_ids)>0 RETURNING id`, id, body.Source, target.Key, target.Name, target.Destination, target.MessageThreadID, body.ScheduledAt, requestKey).Scan(&repostID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 409, "invalid_state")
		return
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": repostID})
}
func (h *Management) changeRepost(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	job, err := strconv.ParseInt(r.PathValue("repost_id"), 10, 64)
	if !ok || err != nil || job <= 0 {
		writeError(w, 400, "invalid_request")
		return
	}
	var body struct {
		Action string     `json:"action"`
		Source *int64     `json:"source_delivery_id"`
		At     *time.Time `json:"scheduled_at"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Action != "cancel" && body.Action != "schedule" || body.At != nil && !body.At.After(time.Now()) {
		writeError(w, 400, "invalid_request")
		return
	}
	tx, err := h.Pool.Begin(r.Context())
	if err != nil {
		managementError(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err = lockRepostPublication(r, tx, id); err != nil {
		managementError(w, err)
		return
	}
	// The completion trigger holds the original before touching its jobs. Use
	// the same order so it cannot miss a reassigned or rescheduled job.
	var lockedSource int64
	err = tx.QueryRow(r.Context(), `SELECT d.id FROM publication_reposts r JOIN publication_deliveries old ON old.id=r.source_delivery_id JOIN publication_deliveries d ON d.id=COALESCE($3::bigint,r.source_delivery_id) WHERE old.publication_id=$1 AND d.publication_id=$1 AND r.id=$2 FOR UPDATE OF d`, id, job, body.Source).Scan(&lockedSource)
	if err != nil {
		managementError(w, err)
		return
	}
	var status string
	var source int64
	err = tx.QueryRow(r.Context(), `SELECT r.status,r.source_delivery_id FROM publication_reposts r JOIN publication_deliveries d ON d.id=r.source_delivery_id WHERE d.publication_id=$1 AND r.id=$2 FOR UPDATE OF r`, id, job).Scan(&status, &source)
	if err != nil {
		managementError(w, err)
		return
	}
	if status != "pending" && status != "retry" && status != "needs_decision" {
		writeError(w, 409, "invalid_state")
		return
	}
	if body.Action == "cancel" {
		_, err = tx.Exec(r.Context(), `UPDATE publication_reposts SET status='cancelled' WHERE id=$1`, job)
	} else {
		if body.Source != nil {
			source = *body.Source
		}
		if lockedSource != source {
			writeError(w, 409, "invalid_state")
			return
		}
		var usable bool
		err = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM publication_deliveries d JOIN publications p ON p.id=d.publication_id WHERE p.id=$1 AND d.id=$2 AND (d.status='sent' AND cardinality(d.message_ids)>0 OR d.status IN ('pending','publishing','retry') AND ($3::timestamptz IS NULL OR $3>=p.scheduled_at)))`, id, source, body.At).Scan(&usable)
		if err == nil && !usable {
			writeError(w, 409, "invalid_state")
			return
		}
		if err == nil {
			_, err = tx.Exec(r.Context(), `UPDATE publication_reposts SET status='pending',source_delivery_id=$2,scheduled_at=$3,retry_at=NULL,last_error=NULL WHERE id=$1`, job, source, body.At)
		}
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		managementError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": job})
}
