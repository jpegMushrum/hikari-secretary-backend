package webauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Keep only controlled labels. OAuth and OIDC errors can include the response
// body, token claims or a URL containing credentials.
type loginFailure struct {
	stage, reason string
	status        int
	claimTypes    map[string]string
	failedField   string
	expectedType  string
}

func failure(stage, reason string) *loginFailure {
	return &loginFailure{stage: stage, reason: reason}
}

func (f *loginFailure) Error() string { return f.stage + ": " + f.reason }

func (h *Handler) logFailure(ctx context.Context, err error) {
	logger := h.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var f *loginFailure
	if !errors.As(err, &f) {
		f = failure("provider", "unknown_error")
	}
	if f.status != 0 {
		logger = logger.With("http_status", f.status)
	}
	if f.claimTypes != nil {
		logger = logger.With("claim_types", f.claimTypes)
	}
	if f.failedField != "" {
		logger = logger.With("failed_field", f.failedField, "expected_type", f.expectedType)
	}
	logger.WarnContext(ctx, "Telegram browser login failed", "stage", f.stage, "reason", f.reason)
}

// Only inspect verified tokens. Neither arbitrary claim names nor decoder
// errors are safe to log: UnmarshalTypeError.Value can include a raw number.
func profileDecodeFailure(token *oidc.IDToken, err error) *loginFailure {
	f := failure("profile", "invalid_claim_type")
	var claims map[string]json.RawMessage
	if token.Claims(&claims) != nil {
		return f
	}
	var mismatch *json.UnmarshalTypeError
	errors.As(err, &mismatch)
	f.claimTypes = make(map[string]string)
	for _, field := range []string{"id", "sub", "given_name", "family_name", "name", "preferred_username", "picture", "azp"} {
		f.claimTypes[field] = claimType(claims[field])
		if mismatch != nil && mismatch.Field == field {
			f.failedField = field
			f.expectedType = mismatch.Type.String()
		}
	}
	return f
}

func claimType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "missing"
	}
	switch raw[0] {
	case '"':
		return "string"
	case '[':
		return "array"
	case '{':
		return "object"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	default:
		return "number"
	}
}

func oauthReason(code string) string {
	switch code {
	case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client",
		"unsupported_grant_type", "unsupported_response_type", "invalid_scope",
		"access_denied", "server_error", "temporarily_unavailable", "invalid_redirect_uri":
		return code
	default:
		return "provider_rejected"
	}
}

func exchangeFailure(err error) *loginFailure {
	var rejected *oauth2.RetrieveError
	var network net.Error
	switch {
	case errors.As(err, &rejected):
		f := failure("token_exchange", oauthReason(rejected.ErrorCode))
		if rejected.Response != nil {
			f.status = rejected.Response.StatusCode
		}
		return f
	case errors.Is(err, context.Canceled):
		return failure("token_exchange", "canceled")
	case errors.As(err, &network):
		if network.Timeout() {
			return failure("token_exchange", "timeout")
		}
		return failure("token_exchange", "network_error")
	default:
		return failure("token_exchange", "invalid_response")
	}
}

// go-oidc only exposes a typed error for expiry. Match known prefixes for
// diagnostics only, never for deciding whether to accept a token.
func verificationFailure(err error) *loginFailure {
	var expired *oidc.TokenExpiredError
	switch msg := err.Error(); {
	case errors.As(err, &expired):
		return failure("id_token", "expired")
	case strings.HasPrefix(msg, "oidc: id token issued by a different provider"):
		return failure("id_token", "issuer_mismatch")
	case strings.HasPrefix(msg, "oidc: expected audience"):
		return failure("id_token", "audience_mismatch")
	case strings.HasPrefix(msg, "failed to verify signature: fetching keys oidc: failed to decode keys"):
		return failure("jwks", "decode_failed")
	case strings.HasPrefix(msg, "failed to verify signature: fetching keys unable to read response body"):
		return failure("jwks", "read_failed")
	case strings.HasPrefix(msg, "failed to verify signature: fetching keys oidc: get keys failed:"):
		return failure("jwks", "http_status")
	case strings.HasPrefix(msg, "failed to verify signature: fetching keys"):
		return failure("jwks", "fetch_failed")
	case strings.HasPrefix(msg, "failed to verify signature"):
		return failure("id_token", "signature_invalid")
	case strings.HasPrefix(msg, "oidc: malformed jwt"):
		return failure("id_token", "malformed")
	default:
		return failure("id_token", "verification_failed")
	}
}
