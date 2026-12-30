package webauth

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	providerCallback = "https://example.org/auth/callback"
	// RFC 7636, appendix B.
	providerVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

func TestTelegramProviderAuthorizationURL(t *testing.T) {
	provider := NewTelegramProvider("12345", "private-secret", providerCallback, false, slog.Default())
	raw := provider.AuthorizationURL("opaque+state", providerVerifier, "unique-nonce")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "oauth.telegram.org" || u.Path != "/auth" ||
		strings.Contains(raw, "private-secret") || strings.Contains(raw, providerVerifier) {
		t.Fatal("unexpected authorization endpoint or exposed credentials")
	}
	for field, expected := range map[string]string{
		"response_type": "code", "client_id": "12345", "redirect_uri": providerCallback,
		"scope": "openid profile telegram:bot_access", "state": "opaque+state", "nonce": "unique-nonce",
		"code_challenge_method": "S256", "code_challenge": "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
	} {
		if u.Query().Get(field) != expected {
			t.Errorf("incorrect %s", field)
		}
	}
}

func TestTelegramProviderExchange(t *testing.T) {
	key, signer := telegramTestSigner(t)
	_, untrusted := telegramTestSigner(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{key}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		client, secret, ok := r.BasicAuth()
		if !ok || client != "12345" || secret != "private-secret" ||
			r.PostFormValue("client_id") != client || r.PostFormValue("client_secret") != "" ||
			r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != providerCallback ||
			r.PostFormValue("code_verifier") != providerVerifier {
			t.Error("invalid token request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": "http://" + r.Host, "aud": client, "sub": "777", "nonce": "unique-nonce",
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
			"id": 9000000001, "given_name": "Taro", "family_name": "Yamada", "preferred_username": "taro",
		}
		tokenSigner := signer
		switch r.PostFormValue("code") {
		case "valid":
		case "wrong-key":
			tokenSigner = untrusted
		case "expired":
			claims["iat"] = now.Add(-time.Minute).Unix()
			claims["exp"] = now.Add(-time.Second).Unix()
		case "future":
			claims["iat"] = now.Add(5 * time.Minute).Unix()
		case "stale":
			claims["iat"] = now.Add(-time.Hour).Unix()
		case "issuer":
			claims["iss"] = "https://example.org"
		case "audience":
			claims["aud"] = "other"
		case "party":
			claims["azp"] = "other"
		case "nonce":
			claims["nonce"] = "other"
		case "missing-nonce":
			delete(claims, "nonce")
		case "rejected-grant":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"private-response"}`))
			return
		case "missing-id":
			delete(claims, "id")
		case "string-id":
			claims["id"] = "9000000001"
		case "malformed-id":
			claims["id"] = "9000000001x"
		case "zero-string-id":
			claims["id"] = "0"
		case "negative-string-id":
			claims["id"] = "-1"
		case "overflow-string-id":
			claims["id"] = "9223372036854775808"
		case "fractional-id":
			claims["id"] = 1.5
		case "null-id":
			claims["id"] = nil
		case "overflow-id":
			claims["id"] = uint64(1) << 63
		case "numeric-azp":
			claims["azp"] = 12345
			claims["picture"] = nil
			claims["private-field"] = "private-value"
		case "negative-id":
			claims["id"] = -1
		default:
			http.Error(w, "private-response", http.StatusBadRequest)
			return
		}
		signed, err := jwt.Signed(tokenSigner).Claims(claims).Serialize()
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "access", "token_type": "Bearer", "id_token": signed})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	provider := newTelegramProvider("12345", "private-secret", providerCallback, server.URL, server.Client().Transport.(*http.Transport), slog.New(slog.DiscardHandler))
	for _, code := range []string{"valid", "string-id"} {
		t.Run(code, func(t *testing.T) {
			identity, err := provider.Exchange(t.Context(), code, providerVerifier, "unique-nonce")
			if err != nil {
				t.Fatal(err)
			}
			if identity.TelegramID != 9000000001 || identity.Username != "taro" ||
				identity.FirstName != "Taro" || identity.LastName != "Yamada" {
				t.Errorf("wrong profile: %+v", identity)
			}
		})
	}
	for code, expected := range map[string]string{
		"wrong-key": "id_token: signature_invalid", "expired": "id_token: expired",
		"future": "id_token: invalid_issued_at", "stale": "id_token: invalid_issued_at",
		"issuer": "id_token: issuer_mismatch", "audience": "id_token: audience_mismatch",
		"party": "profile: authorized_party_mismatch", "nonce": "id_token: nonce_mismatch",
		"missing-nonce": "id_token: missing_nonce", "missing-id": "profile: invalid_telegram_id",
		"malformed-id": "profile: invalid_claim_type", "negative-id": "profile: invalid_telegram_id",
		"zero-string-id": "profile: invalid_telegram_id", "negative-string-id": "profile: invalid_telegram_id",
		"overflow-string-id": "profile: invalid_claim_type", "fractional-id": "profile: invalid_claim_type",
		"null-id":     "profile: invalid_claim_type",
		"numeric-azp": "profile: invalid_claim_type", "overflow-id": "profile: invalid_claim_type",
		"rejected-code": "token_exchange: provider_rejected", "rejected-grant": "token_exchange: invalid_grant",
	} {
		t.Run(code, func(t *testing.T) {
			identity, err := provider.Exchange(t.Context(), code, providerVerifier, "unique-nonce")
			if err == nil || identity.TelegramID != 0 {
				t.Fatal("accepted invalid token")
			}
			if strings.Contains(err.Error(), "private-response") {
				t.Fatal("provider error exposed response contents")
			}
			if err.Error() != expected {
				t.Errorf("wrong error category: got %q want %q", err, expected)
			}
			switch code {
			case "malformed-id", "overflow-string-id":
				checkProfileLog(t, err, "id", "string", "int64")
			case "overflow-id":
				checkProfileLog(t, err, "id", "number", "int64")
			case "numeric-azp":
				checkProfileLog(t, err, "azp", "number", "string")
			case "wrong-key", "nonce":
				checkProfileLog(t, err, "", "", "")
			}
			if code == "rejected-grant" {
				var output bytes.Buffer
				h := Handler{Logger: slog.New(slog.NewJSONHandler(&output, nil))}
				r := httptest.NewRequest("GET", providerCallback+"?code=private-code&state=private-state", nil)
				w := httptest.NewRecorder()
				h.loginError(w, r, "invalid", "/events", err)
				var fields map[string]any
				if err := json.Unmarshal(output.Bytes(), &fields); err != nil {
					t.Fatal(err)
				}
				if fields["stage"] != "token_exchange" || fields["reason"] != "invalid_grant" || fields["http_status"] != float64(400) {
					t.Fatal("missing exchange diagnostics")
				}
				if strings.Contains(output.String(), "private-") || strings.Contains(output.String(), providerVerifier) {
					t.Fatal("log contained sensitive data")
				}
				if w.Header().Get("Location") != "/login?error=invalid&return_to=%2Fevents" {
					t.Fatal("diagnostics changed login redirect")
				}
			}
		})
	}
}

func checkProfileLog(t *testing.T, err error, field, actual, expected string) {
	t.Helper()
	var output bytes.Buffer
	h := Handler{Logger: slog.New(slog.NewJSONHandler(&output, nil))}
	h.logFailure(t.Context(), err)
	for _, private := range []string{"private-", "Taro", "Yamada", "taro", "9000000001", "9223372036854775808", "unique-nonce"} {
		if strings.Contains(output.String(), private) {
			t.Fatal("profile log leaked sensitive data")
		}
	}
	var entry struct {
		Types    map[string]string `json:"claim_types"`
		Field    string            `json:"failed_field"`
		Expected string            `json:"expected_type"`
	}
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if field == "" {
		if entry.Types != nil || entry.Field != "" || entry.Expected != "" {
			t.Fatal("inspected profile before verifying token and nonce")
		}
		return
	}
	if entry.Field != field || entry.Expected != expected || entry.Types[field] != actual {
		t.Errorf("expected %s to report %s instead of %s, got %+v", field, actual, expected, entry)
	}
	if entry.Types["given_name"] != "string" || entry.Types["name"] != "missing" ||
		(field == "azp" && entry.Types["picture"] != "null") {
		t.Error("profile diagnostics did not distinguish present, missing and null fields")
	}
}

func TestLoginDiagnosticsDiscardUnknownErrors(t *testing.T) {
	var output bytes.Buffer
	h := Handler{Logger: slog.New(slog.NewJSONHandler(&output, nil))}
	h.logFailure(t.Context(), errors.New("private-account"))
	h.logFailure(t.Context(), failure("callback", oauthReason("private-value")))
	if strings.Contains(output.String(), "private-") || !strings.Contains(output.String(), "unknown_error") || !strings.Contains(output.String(), "provider_rejected") {
		t.Fatal("unexpected data in fallback log")
	}
}

func telegramTestSigner(t *testing.T) (jose.JSONWebKey, jose.Signer) {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := jose.JSONWebKey{Key: &private.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: private},
		(&jose.SignerOptions{}).WithHeader("kid", key.KeyID))
	if err != nil {
		t.Fatal(err)
	}
	return key, signer
}
