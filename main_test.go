package main

import (
	"strings"
	"testing"

	"github.com/graceemlin/101weiqi-bot/bot"
)

func TestLoadConfig_Success(t *testing.T) {
	origToken := bot.BotToken
	origUser := bot.Username
	origPass := bot.Password
	t.Cleanup(func() {
		bot.BotToken = origToken
		bot.Username = origUser
		bot.Password = origPass
	})

	env := map[string]string{
		envDiscordBotToken: "  secret-discord-token \n",
		envWeiqiUsername:   "  weiqi_bot_user  ",
		envWeiqiPassword:   " p@ss with spaces ",
	}

	if err := loadConfig(func(k string) string { return env[k] }); err != nil {
		t.Fatalf("loadConfig returned unexpected error: %v", err)
	}

	if bot.BotToken != "secret-discord-token" {
		t.Errorf("BotToken = %q, want %q", bot.BotToken, "secret-discord-token")
	}
	if bot.Username != "weiqi_bot_user" {
		t.Errorf("Username = %q, want %q", bot.Username, "weiqi_bot_user")
	}
	if bot.Password != " p@ss with spaces " {
		t.Errorf("Password = %q, want %q", bot.Password, " p@ss with spaces ")
	}
	if bot.CacheDir != "cache" {
		t.Errorf("CacheDir = %q, want %q", bot.CacheDir, "cache")
	}
	if bot.CacheFile != "cache/friends.txt" {
		t.Errorf("CacheFile = %q, want %q", bot.CacheFile, "cache/friends.txt")
	}
	if bot.HistogramFile != "cache/histogram.png" {
		t.Errorf("HistogramFile = %q, want %q", bot.HistogramFile, "cache/histogram.png")
	}
	if bot.LoginURL == "" || bot.LoginWQURL == "" || bot.HomeURL == "" || bot.LeaderboardURL == "" || bot.AttentionURL == "" || bot.ProfileURL == "" {
		t.Errorf("expected all 101weiqi URLs to be configured")
	}
}

func TestLoadConfig_MissingVars(t *testing.T) {
	tests := []struct {
		name        string
		env         map[string]string
		wantMissing []string
	}{
		{
			name:        "all missing",
			env:         map[string]string{},
			wantMissing: []string{envDiscordBotToken, envWeiqiUsername, envWeiqiPassword},
		},
		{
			name: "missing token",
			env: map[string]string{
				envWeiqiUsername: "user",
				envWeiqiPassword: "pw",
			},
			wantMissing: []string{envDiscordBotToken},
		},
		{
			name: "whitespace-only token and username",
			env: map[string]string{
				envDiscordBotToken: "   \t\n",
				envWeiqiUsername:   "  ",
				envWeiqiPassword:   "pw",
			},
			wantMissing: []string{envDiscordBotToken, envWeiqiUsername},
		},
		{
			name: "missing password",
			env: map[string]string{
				envDiscordBotToken: "tok",
				envWeiqiUsername:   "user",
			},
			wantMissing: []string{envWeiqiPassword},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(func(k string) string { return tc.env[k] })
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			for _, name := range tc.wantMissing {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("error %q does not mention missing env var %q", err.Error(), name)
				}
			}
		})
	}
}
