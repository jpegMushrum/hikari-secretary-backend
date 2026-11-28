package botapi

import (
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
)

func validMessageIDs(ids []int64) bool {
	if len(ids) > 100 {
		return false
	}
	var prev int64
	for _, id := range ids {
		if id <= prev {
			return false
		}
		prev = id
	}
	return true
}
func (h *Handler) claimRepost(w http.ResponseWriter, r *http.Request) {
	var job struct {
		ID          int64   `json:"id"`
		Attempts    int     `json:"attempts"`
		Destination string  `json:"destination"`
		Thread      *int64  `json:"message_thread_id"`
		Source      string  `json:"source_chat_id"`
		IDs         []int64 `json:"message_ids"`
	}
	// A worker can lose the acknowledgement of a successful Telegram call.
	// Quarantine an expired claim; only an administrator can authorize resending it.
	if _, err := h.pool.Exec(r.Context(), `UPDATE publication_reposts SET status=CASE WHEN cancel_requested THEN 'cancelled' ELSE 'needs_decision' END,last_error='Нет подтверждения отправки. Проверьте чат' WHERE status='publishing' AND COALESCE(claimed_at,created_at)<now()-interval '5 minutes'`); err != nil {
		writeError(w, 500, "internal_error")
		return
	}
	err := h.pool.QueryRow(r.Context(), `WITH due AS (
 SELECT r.id,d.destination AS source_chat_id,d.message_ids
 FROM publication_reposts r JOIN publication_deliveries d ON d.id=r.source_delivery_id JOIN publications p ON p.id=d.publication_id
 WHERE p.status<>'cancelled' AND d.status='sent' AND cardinality(d.message_ids)>0 AND r.status IN ('pending','retry')
 AND COALESCE(r.retry_at,r.scheduled_at,now())<=now() AND (r.scheduled_at IS NULL OR r.scheduled_at<=now())
 AND NOT EXISTS(SELECT 1 FROM event_publication_references ref JOIN events e ON ref.event_id=e.id WHERE ref.external_publication_id=p.id::text AND e.status='cancelled')
 ORDER BY COALESCE(r.retry_at,r.scheduled_at,r.created_at),r.id FOR UPDATE OF r SKIP LOCKED LIMIT 1)
 UPDATE publication_reposts r SET status='publishing',claimed_at=now(),attempts=r.attempts+1 FROM due WHERE due.id=r.id
 RETURNING r.id,r.attempts,r.destination,r.message_thread_id,due.source_chat_id,due.message_ids`).Scan(&job.ID, &job.Attempts, &job.Destination, &job.Thread, &job.Source, &job.IDs)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(204)
		return
	}
	if err != nil {
		writeError(w, 500, "internal_error")
		return
	}
	writeJSON(w, 200, job)
}
func (h *Handler) finishRepost(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(r, "id")
	var body struct {
		Attempt int     `json:"attempt"`
		Status  string  `json:"status"`
		Reason  string  `json:"reason"`
		IDs     []int64 `json:"message_ids"`
		Delay   int     `json:"retry_seconds"`
	}
	if !ok {
		writeError(w, 400, "invalid_request")
		return
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Attempt < 1 || !validMessageIDs(body.IDs) || len(body.Reason) > 4096 || body.Delay < 0 || body.Delay > 86400 {
		writeError(w, 400, "invalid_request")
		return
	}
	sourceLost := body.Status == "source_unavailable"
	if sourceLost {
		body.Status = "needs_decision"
	}
	if body.Status != "retry" && body.Status != "needs_decision" && body.Status != "sent" {
		writeError(w, 400, "invalid_request")
		return
	}
	tx, err := h.pool.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "internal_error")
		return
	}
	defer tx.Rollback(r.Context())
	var source int64
	err = tx.QueryRow(r.Context(), `SELECT d.id FROM publication_reposts r JOIN publication_deliveries d ON d.id=r.source_delivery_id WHERE r.id=$1 FOR UPDATE OF d`, id).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "not_found")
		return
	}
	if err != nil {
		writeError(w, 500, "internal_error")
		return
	}
	err = tx.QueryRow(r.Context(), `UPDATE publication_reposts r SET status=CASE WHEN $3<>'sent' AND (r.cancel_requested OR p.status='cancelled' OR EXISTS(SELECT 1 FROM event_publication_references ref JOIN events e ON ref.event_id=e.id WHERE ref.external_publication_id=p.id::text AND e.status='cancelled')) THEN 'cancelled' ELSE $3 END,
 message_ids=$4,last_error=nullif($5,''),retry_at=CASE WHEN $3='retry' THEN now()+make_interval(secs=>$6) END,sent_at=CASE WHEN $3='sent' THEN now() END
 FROM publication_deliveries d JOIN publications p ON p.id=d.publication_id
 WHERE r.id=$1 AND r.source_delivery_id=d.id AND r.attempts=$2 AND r.status='publishing' AND ($3<>'sent' OR cardinality($4::bigint[])=cardinality(d.message_ids)) RETURNING r.source_delivery_id`, id, body.Attempt, body.Status, body.IDs, body.Reason, body.Delay).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		// The first acknowledgement may have committed even if the response was lost.
		var acknowledged bool
		if err = tx.QueryRow(r.Context(), `SELECT attempts=$2 AND message_ids IS NOT DISTINCT FROM $4::bigint[] AND (status=$3 OR status='cancelled' AND cancel_requested AND $3<>'sent') FROM publication_reposts WHERE id=$1`, id, body.Attempt, body.Status, body.IDs).Scan(&acknowledged); err != nil || !acknowledged {
			writeError(w, 409, "invalid_state")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if err == nil && sourceLost {
		_, err = tx.Exec(r.Context(), `UPDATE publication_reposts SET status=CASE WHEN cancel_requested THEN 'cancelled' ELSE 'needs_decision' END,last_error=$2 WHERE source_delivery_id=$1 AND status IN ('pending','retry')`, source, body.Reason)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		writeError(w, 500, "internal_error")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
