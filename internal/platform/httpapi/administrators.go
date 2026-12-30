package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/administrators"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/serviceauth"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

type AdminDirectory interface {
	IsAdmin(context.Context, int64) (bool, error)
	IsSuperadmin(int64) bool
	IDs(context.Context) ([]int64, error)
	List(context.Context) ([]administrators.Administrator, error)
	Set(context.Context, int64, int64, bool) error
}

func mountAdministrators(mux *http.ServeMux, auth Authenticator, bot *serviceauth.Validator, directory AdminDirectory) {
	mux.Handle("GET /internal/bot/v1/administrators", requireBotService(bot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids, err := directory.IDs(r.Context())
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"telegram_ids": ids})
	})))

	const path = "/api/v1/admin/administrators"
	manage := requireTelegram(auth, func(w http.ResponseWriter, r *http.Request, actor telegramauth.Identity) {
		if !directory.IsSuperadmin(actor.TelegramID) {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			admins, err := directory.List(r.Context())
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "service_unavailable")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": admins})
			return
		}

		id, err := strconv.ParseInt(r.PathValue("telegram_id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		err = directory.Set(r.Context(), actor.TelegramID, id, r.Method == http.MethodPut)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, administrators.ErrForbidden):
			writeError(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, administrators.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found")
		default:
			writeError(w, http.StatusInternalServerError, "internal_error")
		}
	})
	mux.Handle("GET "+path, manage)
	mux.Handle("PUT "+path+"/{telegram_id}", manage)
	mux.Handle("DELETE "+path+"/{telegram_id}", manage)
}
