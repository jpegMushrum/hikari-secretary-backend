package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type WebConfig struct {
	Origin, ClientID, ClientSecret, BotUsername string
	LocalTLS12                                  bool
}

func loadWebConfig() (WebConfig, error) {
	var cfg WebConfig
	raw := strings.TrimSpace(os.Getenv("WEB_ORIGIN"))
	if raw == "" {
		return cfg, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") {
		return cfg, fmt.Errorf("WEB_ORIGIN must be an HTTPS origin without path or credentials")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return cfg, fmt.Errorf("invalid WEB_ORIGIN port")
		}
	}
	cfg.Origin = "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	cfg.LocalTLS12 = os.Getenv("APP_ENV") == "development" && cfg.Origin == "https://dev.hikari-club.com:5175" && os.Getenv("LOCAL_TELEGRAM_TLS_MAX") == "TLSv1.2"
	cfg.ClientID = strings.TrimSpace(os.Getenv("TELEGRAM_LOGIN_CLIENT_ID"))
	cfg.ClientSecret = strings.TrimSpace(os.Getenv("TELEGRAM_LOGIN_CLIENT_SECRET"))
	if (cfg.ClientID == "") != (cfg.ClientSecret == "") {
		return cfg, fmt.Errorf("configure both TELEGRAM_LOGIN_CLIENT_ID and TELEGRAM_LOGIN_CLIENT_SECRET")
	}
	if cfg.ClientID != "" {
		if n, err := strconv.ParseInt(cfg.ClientID, 10, 64); err != nil || n <= 0 {
			return cfg, fmt.Errorf("invalid TELEGRAM_LOGIN_CLIENT_ID")
		}
	}
	cfg.BotUsername, err = optionalTelegramUsername("WEB_BOT_USERNAME")
	return cfg, err
}
