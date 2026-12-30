package webauth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
)

type TelegramProvider struct {
	config      oauth2.Config
	tokenClient *http.Client
	verifier    *oidc.IDTokenVerifier
}

func NewTelegramProvider(clientID, clientSecret, redirectURL string, localTLS12 bool, logger *slog.Logger) *TelegramProvider {
	base := http.DefaultTransport.(*http.Transport)
	if localTLS12 {
		base = base.Clone()
		base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	}
	return newTelegramProvider(clientID, clientSecret, redirectURL, "https://oauth.telegram.org", base, logger)
}

func newLoginClient(base *http.Transport, logger *slog.Logger) *http.Client {
	return &http.Client{
		Transport: loginTransport{base: base, logger: logger},
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newTelegramProvider(clientID, clientSecret, redirectURL, issuer string, base *http.Transport, logger *slog.Logger) *TelegramProvider {
	// Both endpoints use the same host. Clone the transport once so JWKS
	// cannot reuse the token exchange connection, even with HTTP/2.
	keysClient := newLoginClient(base.Clone(), logger)
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), keysClient), issuer+"/.well-known/jwks.json")
	return &TelegramProvider{
		tokenClient: newLoginClient(base, logger),
		config: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Scopes:       []string{oidc.ScopeOpenID, "profile", "telegram:bot_access"},
			Endpoint: oauth2.Endpoint{
				AuthURL:   issuer + "/auth",
				TokenURL:  issuer + "/token",
				AuthStyle: oauth2.AuthStyleInHeader,
			},
		},
		verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
			ClientID:             clientID,
			SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256},
		}),
	}
}

func (p *TelegramProvider) AuthorizationURL(state, verifier, nonce string) string {
	return p.config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
}

func (p *TelegramProvider) Exchange(ctx context.Context, code, verifier, nonce string) (telegramauth.Identity, error) {
	if code == "" || verifier == "" || nonce == "" {
		return telegramauth.Identity{}, failure("token_exchange", "incomplete_request")
	}
	token, err := p.config.Exchange(oidc.ClientContext(ctx, p.tokenClient), code,
		oauth2.VerifierOption(verifier), oauth2.SetAuthURLParam("client_id", p.config.ClientID))
	if err != nil {
		return telegramauth.Identity{}, exchangeFailure(err)
	}
	rawIDToken, _ := token.Extra("id_token").(string)
	if rawIDToken == "" {
		return telegramauth.Identity{}, failure("token_exchange", "missing_id_token")
	}
	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	switch {
	case err != nil:
		return telegramauth.Identity{}, verificationFailure(err)
	case idToken.Nonce == "":
		return telegramauth.Identity{}, failure("id_token", "missing_nonce")
	case idToken.Nonce != nonce:
		return telegramauth.Identity{}, failure("id_token", "nonce_mismatch")
	case idToken.Subject == "":
		return telegramauth.Identity{}, failure("id_token", "missing_subject")
	case len(idToken.Audience) != 1:
		return telegramauth.Identity{}, failure("id_token", "audience_count")
	}
	now := time.Now()
	if idToken.IssuedAt.Before(now.Add(-10*time.Minute)) || idToken.IssuedAt.After(now.Add(time.Minute)) ||
		!idToken.IssuedAt.Before(idToken.Expiry) {
		return telegramauth.Identity{}, failure("id_token", "invalid_issued_at")
	}
	// The OIDC subject is distinct from the user ID used by Telegram Bot API.
	var profile struct {
		ID         json.RawMessage `json:"id"`
		FirstName  string          `json:"given_name"`
		LastName   string          `json:"family_name"`
		Name       string          `json:"name"`
		Username   string          `json:"preferred_username"`
		Authorized string          `json:"azp"`
	}
	if err := idToken.Claims(&profile); err != nil {
		return telegramauth.Identity{}, profileDecodeFailure(idToken, err)
	}
	telegramID, err := parseTelegramID(profile.ID)
	if err != nil {
		f := profileDecodeFailure(idToken, err)
		f.failedField, f.expectedType = "id", "int64"
		return telegramauth.Identity{}, f
	}
	switch {
	case telegramID <= 0:
		return telegramauth.Identity{}, failure("profile", "invalid_telegram_id")
	case profile.Authorized != "" && profile.Authorized != p.config.ClientID:
		return telegramauth.Identity{}, failure("profile", "authorized_party_mismatch")
	}
	if profile.FirstName == "" && profile.LastName == "" {
		profile.FirstName = strings.TrimSpace(profile.Name)
	}
	return telegramauth.Identity{
		TelegramID: telegramID,
		FirstName:  profile.FirstName,
		LastName:   profile.LastName,
		Username:   profile.Username,
	}, nil
}

// Telegram sends id as either a JSON number or a quoted decimal.
// json.Number accepts both without converting through float64.
func parseTelegramID(raw json.RawMessage) (int64, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, err
	}
	return number.Int64()
}
