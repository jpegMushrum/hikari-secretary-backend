package adminapi

import (
	"net/http"
	"strconv"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/publicationmedia"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramemoji"
)

// Media is addressed by publication and ordinal, never by client-supplied path.
func (h *Management) publicationMedia(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	position, err := strconv.Atoi(r.PathValue("position"))
	if !ok || err != nil || position < 0 {
		writeError(w, 400, "invalid_request")
		return
	}
	var path string
	err = h.Pool.QueryRow(r.Context(), "SELECT path FROM publication_media WHERE publication_id=$1 ORDER BY position OFFSET $2 LIMIT 1", id, position).Scan(&path)
	if err != nil {
		managementError(w, err)
		return
	}
	publicationmedia.Serve(w, r, h.Pool, path)
}

func (h *Management) publicationEmoji(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	emojiID := r.PathValue("emoji_id")
	if !ok || !telegramemoji.ValidID(emojiID) {
		writeError(w, 400, "invalid_request")
		return
	}
	var entities []any
	var rich map[string]any
	err := h.Pool.QueryRow(r.Context(), "SELECT entities, rich_message FROM publications WHERE id=$1", id).Scan(&entities, &rich)
	if err != nil {
		managementError(w, err)
		return
	}
	if h.ServeEmoji == nil || !telegramemoji.Contains(entities, rich, emojiID) {
		writeError(w, 404, "not_found")
		return
	}
	h.ServeEmoji(w, r, emojiID)
}
