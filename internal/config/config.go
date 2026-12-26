package config

import (
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

type Config struct {
	TelegramBotToken     string         `env:"TELEGRAM_BOT_TOKEN"`
	TelegramAllowedUsers string         `env:"TELEGRAM_ALLOWED_USERS"`
	AllowedUserIDs       map[int64]bool `env:"-"`
	DBPath               string         `env:"DB_PATH" envDefault:"/data/gosift.db"`
	LogLevel             slog.Level     `env:"LOG_LEVEL" envDefault:"info"`
	LogFormat            string         `env:"LOG_FORMAT" envDefault:"text"`
	ParseInterval        time.Duration  `env:"PARSE_INTERVAL" envDefault:"15m"`
	ParseJitter          time.Duration  `env:"PARSE_JITTER" envDefault:"3s"`
	ParseTimeout         time.Duration  `env:"PARSE_TIMEOUT" envDefault:"20s"`
	ParseRetries         int            `env:"PARSE_RETRIES" envDefault:"3"`
	ParseRetryBackoff    time.Duration  `env:"PARSE_RETRY_BACKOFF" envDefault:"5s"`
	NotifyAlertInterval  time.Duration  `env:"NOTIFY_ALERT_INTERVAL" envDefault:"1h"`
	HTTPProxy            string         `env:"HTTP_PROXY"`
	StoreBaseURL         string         `env:"STORE_KOMISSIONKI_BASE_URL" envDefault:"https://komissionki.ru"`
	StoreAPIURL          string         `env:"STORE_KOMISSIONKI_API_URL" envDefault:"https://saf.komissionki.ru"`
	StoreCDNURL          string         `env:"STORE_KOMISSIONKI_CDN_URL" envDefault:"https://c.komissionki.ru"`
	StoreCDNFallbacks    string         `env:"STORE_KOMISSIONKI_CDN_FALLBACKS" envDefault:"https://cdny.komissionki.ru"`
	StoreEnabled         bool           `env:"STORE_KOMISSIONKI_ENABLED" envDefault:"true"`
	StoreRPS             float64        `env:"STORE_KOMISSIONKI_RPS" envDefault:"0.5"`
}

func Load() (*Config, error) {
	cfg := &Config{}
	if err := env.Parse(cfg); err != nil {
		return nil, fmt.Errorf("parse env: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if c.TelegramBotToken == "" {
		return fmt.Errorf("TELEGRAM_BOT_TOKEN is required")
	}
	allowed, err := parseAllowedUsers(c.TelegramAllowedUsers)
	if err != nil {
		return err
	}
	c.AllowedUserIDs = allowed
	switch c.LogFormat {
	case "text", "json":
	default:
		return fmt.Errorf("LOG_FORMAT must be text or json")
	}
	if c.ParseInterval <= 0 || c.ParseTimeout <= 0 || c.ParseRetryBackoff <= 0 || c.NotifyAlertInterval <= 0 {
		return fmt.Errorf("PARSE_INTERVAL, PARSE_TIMEOUT, PARSE_RETRY_BACKOFF and NOTIFY_ALERT_INTERVAL must be positive")
	}
	if c.ParseRetries < 0 || c.ParseJitter < 0 {
		return fmt.Errorf("PARSE_RETRIES and PARSE_JITTER must be non-negative")
	}
	if c.StoreRPS <= 0 || math.IsNaN(c.StoreRPS) || math.IsInf(c.StoreRPS, 0) {
		return fmt.Errorf("STORE_KOMISSIONKI_RPS must be finite and positive")
	}
	return nil
}

func parseAllowedUsers(raw string) (map[int64]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := make(map[int64]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("TELEGRAM_ALLOWED_USERS contains an empty entry")
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("TELEGRAM_ALLOWED_USERS contains invalid user ID %q", part)
		}
		out[id] = true
	}
	return out, nil
}
