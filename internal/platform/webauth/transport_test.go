package webauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestLoginSeparatesHTTP2ConnectionsAndKeepsCachedKeys(t *testing.T) {
	key, signer := telegramTestSigner(t)
	var mu sync.Mutex
	var tokens, keys []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("expected HTTP/2, got %s", r.Proto)
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			tokens = append(tokens, r.RemoteAddr)
			now := time.Now()
			token, err := jwt.Signed(signer).Claims(map[string]any{
				"iss": "https://" + r.Host, "aud": "12345", "sub": "777", "id": 42,
				"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": r.PostFormValue("code"),
			}).Serialize()
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "test", "id_token": token})
		case "/.well-known/jwks.json":
			keys = append(keys, r.RemoteAddr)
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{key}})
		default:
			http.NotFound(w, r)
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	p := newTelegramProvider("12345", "test-secret", providerCallback, server.URL, server.Client().Transport.(*http.Transport), slog.New(slog.DiscardHandler))
	for _, code := range []string{"first", "second"} {
		if _, err := p.Exchange(t.Context(), code, providerVerifier, code); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) != 2 || len(keys) != 1 {
		t.Fatalf("two logins should fetch keys once, got %d exchanges and %d key requests", len(tokens), len(keys))
	}
	if tokens[0] == keys[0] {
		t.Error("JWKS used the token exchange connection")
	}
	if tokens[0] != tokens[1] {
		t.Error("token exchange lost connection reuse")
	}
}

func TestLoginHTTPConnectionDiagnostics(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "private-cookie")
		_, _ = io.WriteString(w, "private-response")
	}))
	defer server.Close()
	var logs bytes.Buffer
	client := server.Client()
	client.Transport = loginTransport{base: client.Transport, logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	for _, connection := range []string{"new", "reused"} {
		req, err := http.NewRequest("POST", server.URL+"/token?secret=private-query", strings.NewReader("private-code"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer private-token")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(data) != "private-response" {
			t.Fatal("transport changed response")
		}
		if strings.Contains(logs.String(), "private-") {
			t.Fatal("HTTP diagnostics exposed sensitive data")
		}
		var event map[string]any
		if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event["connection"] != connection || event["stage"] != "token_exchange" ||
			event["result"] != "ok" || event["http_status"] != float64(200) ||
			event["tls"] == nil || event["http"] != resp.Proto || event["duration_ms"] == nil {
			t.Errorf("missing connection diagnostics: %v", event)
		}
		logs.Reset()
	}
}

func TestLoginJWKSFailureDiagnostics(t *testing.T) {
	_, signer := telegramTestSigner(t)
	token, err := jwt.Signed(signer).Claims(jwt.Claims{Subject: "private-subject"}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		status         int
		reason, result string
	}{
		{"unavailable", 503, "http_status", "http_status"},
		{"truncated", 200, "read_failed", "unexpected_eof"},
		{"invalid JSON", 200, "decode_failed", "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/token" {
					_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "private-access", "id_token": token})
					return
				}
				if tc.name == "truncated" {
					w.Header().Set("Content-Length", "1000")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "private-key-response")
			}))
			defer server.Close()
			p := newTelegramProvider("12345", "private-secret", providerCallback, server.URL, server.Client().Transport.(*http.Transport), logger)
			_, err := p.Exchange(t.Context(), "private-code", providerVerifier, "private-nonce")
			if err == nil {
				t.Fatal("accepted unusable JWKS")
			}
			(&Handler{Logger: logger}).logFailure(t.Context(), err)
			if strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), token) {
				t.Fatal("sensitive OIDC log")
			}
			decoder := json.NewDecoder(&logs)
			var httpEvent, failureEvent bool
			for decoder.More() {
				var event map[string]any
				if err := decoder.Decode(&event); err != nil {
					t.Fatal(err)
				}
				if event["stage"] != "jwks" {
					continue
				}
				if event["http_status"] == float64(tc.status) && event["result"] == tc.result {
					httpEvent = true
					if tc.reason == "read_failed" && event["phase"] != "read_body" {
						t.Error("wrong failure phase")
					}
				}
				if event["reason"] == tc.reason {
					failureEvent = true
				}
			}
			if !httpEvent || !failureEvent {
				t.Errorf("missing diagnostics: http=%v failure=%v error=%v", httpEvent, failureEvent, err)
			}
		})
	}
}

func TestLoginHTTPTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	var logs bytes.Buffer
	client := server.Client()
	client.Transport = loginTransport{base: client.Transport, logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/.well-known/jwks.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("expected timeout")
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["phase"] != "wait_headers" || event["result"] != "timeout" || event["http_status"] != nil {
		t.Errorf("unexpected timeout log: %v", event)
	}
}
