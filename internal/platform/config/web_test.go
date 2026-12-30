package config

import "testing"

func TestWebConfig(t *testing.T) {
	t.Setenv("TELEGRAM_LOGIN_CLIENT_SECRET", "")
	t.Setenv("TELEGRAM_LOGIN_CLIENT_ID", "")
	t.Setenv("WEB_BOT_USERNAME", "")
	for _, origin := range []string{"http://example.org", "https://example.org/login", "https://example.org?redirect=1", "https://user:pass@example.org", "https://example.org:65536"} {
		t.Setenv("WEB_ORIGIN", origin)
		if _, err := loadWebConfig(); err == nil {
			t.Errorf("accepted %q", origin)
		}
	}
	t.Setenv("WEB_ORIGIN", "https://EXAMPLE.org:443")
	if cfg, err := loadWebConfig(); err != nil || cfg.Origin != "https://example.org" {
		t.Fatal("default port normalization failed", err)
	}
	t.Setenv("TELEGRAM_LOGIN_CLIENT_ID", "42")
	if _, err := loadWebConfig(); err == nil {
		t.Error("accepted partial login config")
	}
	t.Setenv("TELEGRAM_LOGIN_CLIENT_SECRET", "test")
	t.Setenv("WEB_ORIGIN", "https://dev.hikari-club.com:5175")
	t.Setenv("LOCAL_TELEGRAM_TLS_MAX", "TLSv1.2")
	t.Setenv("APP_ENV", "development")
	if cfg, err := loadWebConfig(); err != nil || cfg.Origin != "https://dev.hikari-club.com:5175" || !cfg.LocalTLS12 {
		t.Fatal("local origin lost port", err)
	}
	t.Setenv("APP_ENV", "production")
	if cfg, err := loadWebConfig(); err != nil || cfg.LocalTLS12 {
		t.Fatal("local TLS setting leaked into production", err)
	}
}
