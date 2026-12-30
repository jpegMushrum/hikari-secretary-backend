package requestcontext

import (
	"context"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

type administratorKey struct{}

type MemberIdentity struct {
	Telegram     telegramauth.Identity
	IsAdmin      bool
	IsSuperadmin bool
}
type memberKey struct{}

func WithMember(ctx context.Context, identity MemberIdentity) context.Context {
	return context.WithValue(ctx, memberKey{}, identity)
}
func Member(ctx context.Context) (MemberIdentity, bool) {
	v, ok := ctx.Value(memberKey{}).(MemberIdentity)
	return v, ok
}

func WithAdministrator(ctx context.Context, identity telegramauth.Identity) context.Context {
	return context.WithValue(ctx, administratorKey{}, identity)
}

func Administrator(ctx context.Context) (telegramauth.Identity, bool) {
	identity, ok := ctx.Value(administratorKey{}).(telegramauth.Identity)
	return identity, ok
}

// TelegramID identifies the caller in either authenticated API.
func TelegramID(ctx context.Context) (int64, bool) {
	if m, ok := Member(ctx); ok {
		return m.Telegram.TelegramID, true
	}
	a, ok := Administrator(ctx)
	return a.TelegramID, ok
}
