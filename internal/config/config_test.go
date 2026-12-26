package config

import (
	"math"
	"testing"
	"time"
)

func baseConfig() *Config {
	return &Config{
		TelegramBotToken:    "test-token",
		LogFormat:           "text",
		ParseInterval:       15 * time.Minute,
		ParseJitter:         3 * time.Second,
		ParseTimeout:        20 * time.Second,
		ParseRetries:        3,
		ParseRetryBackoff:   5 * time.Second,
		NotifyAlertInterval: time.Hour,
		StoreRPS:            0.5,
	}
}

func TestValidateAllowedUsersFailClosed(t *testing.T) {
	c := baseConfig()
	c.TelegramAllowedUsers = " 123, 456 "
	if err := c.validate(); err != nil {
		t.Fatalf("valid list failed: %v", err)
	}
	if len(c.AllowedUserIDs) != 2 || !c.AllowedUserIDs[123] || !c.AllowedUserIDs[456] {
		t.Fatalf("unexpected AllowedUserIDs: %v", c.AllowedUserIDs)
	}

	for _, bad := range []string{"@username", "123,", "123,abc", "-1", "0", ","} {
		c := baseConfig()
		c.TelegramAllowedUsers = bad
		if err := c.validate(); err == nil {
			t.Errorf("expected error for TelegramAllowedUsers=%q", bad)
		}
	}
}

func TestValidateRejectsInvalidOperationalValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"negative retries", func(c *Config) { c.ParseRetries = -1 }},
		{"negative jitter", func(c *Config) { c.ParseJitter = -time.Second }},
		{"zero alert interval", func(c *Config) { c.NotifyAlertInterval = 0 }},
		{"nan rps", func(c *Config) { c.StoreRPS = math.NaN() }},
		{"inf rps", func(c *Config) { c.StoreRPS = math.Inf(1) }},
		{"zero rps", func(c *Config) { c.StoreRPS = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseConfig()
			tc.mutate(c)
			if err := c.validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
