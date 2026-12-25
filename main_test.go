package main

import (
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	t.Run("populates credentials and defaults", func(t *testing.T) {
		env := map[string]string{
			envDiscordBotToken: "  tok-123  ",
			envWeiqiUsername:   "  mybot ",
			envWeiqiPassword:   " p@ss with spaces ",
		}
		cfg, err := loadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("loadConfig() error: %v", err)
		}
		if cfg.BotToken != "tok-123" {
			t.Errorf("BotToken = %q, want tok-123", cfg.BotToken)
		}
		if cfg.Username != "mybot" {
			t.Errorf("Username = %q, want mybot", cfg.Username)
		}
		if cfg.Password != " p@ss with spaces " {
			t.Errorf("Password should not be trimmed, got %q", cfg.Password)
		}
		if cfg.CacheDir != "cache" || cfg.CacheFile != "cache/friends.txt" || cfg.HistogramFile != "cache/histogram.png" {
			t.Errorf("unexpected cache defaults: %+v", cfg)
		}
		if cfg.RetryBaseDelay <= 0 || cfg.RetryMaxDelay < cfg.RetryBaseDelay {
			t.Errorf("unexpected retry defaults: base=%v max=%v", cfg.RetryBaseDelay, cfg.RetryMaxDelay)
		}
	})

	t.Run("reports all missing required env vars", func(t *testing.T) {
		_, err := loadConfig(func(string) string { return "" })
		if err == nil {
			t.Fatal("expected error when env vars are missing")
		}
		for _, name := range []string{envDiscordBotToken, envWeiqiUsername, envWeiqiPassword} {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q missing %q", err.Error(), name)
			}
		}
	})
}
