package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/graceemlin/101weiqi-bot/bot"
)

const (
	envDiscordBotToken       = "DISCORD_BOT_TOKEN"
	envDiscordGuildID        = "DISCORD_GUILD_ID"
	envDiscordDisableCmdSync = "DISCORD_DISABLE_COMMAND_SYNC"
	envWeiqiUsername         = "WEIQI_USERNAME"
	envWeiqiPassword         = "WEIQI_PASSWORD"
)

func parseBoolEnv(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return trimmed == "1" || strings.EqualFold(trimmed, "true")
}

func loadConfig(getenv func(string) string) (bot.Config, error) {
	botToken := strings.TrimSpace(getenv(envDiscordBotToken))
	username := strings.TrimSpace(getenv(envWeiqiUsername))
	password := getenv(envWeiqiPassword)

	var missing []string
	if botToken == "" {
		missing = append(missing, envDiscordBotToken)
	}
	if username == "" {
		missing = append(missing, envWeiqiUsername)
	}
	if password == "" {
		missing = append(missing, envWeiqiPassword)
	}
	if len(missing) > 0 {
		return bot.Config{}, fmt.Errorf("missing required environment variable(s): %s", strings.Join(missing, ", "))
	}

	cfg := bot.DefaultConfig()
	cfg.BotToken = botToken
	cfg.Username = username
	cfg.Password = password
	cfg.GuildID = strings.TrimSpace(getenv(envDiscordGuildID))
	cfg.DisableCommandSync = parseBoolEnv(getenv(envDiscordDisableCmdSync))
	cfg.AllowDeferredLogin = true

	return cfg, nil
}

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	b, err := bot.New(cfg)
	if err != nil {
		log.Fatalf("Error creating bot: %v", err)
	}
	if err := b.Init(); err != nil {
		log.Fatalf("Error initializing bot: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := b.Run(ctx); err != nil {
		log.Fatalf("Error running bot: %v", err)
	}
}
