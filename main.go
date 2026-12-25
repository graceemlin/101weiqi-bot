package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/graceemlin/101weiqi-bot/bot"
)

const (
	envDiscordBotToken = "DISCORD_BOT_TOKEN"
	envWeiqiUsername   = "WEIQI_USERNAME"
	envWeiqiPassword   = "WEIQI_PASSWORD"
)

func loadConfig(getenv func(string) string) error {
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
		return fmt.Errorf("missing required environment variable(s): %s", strings.Join(missing, ", "))
	}

	bot.BotToken = botToken
	bot.Username = username
	bot.Password = password

	bot.CacheDir = "cache"
	bot.CacheFile = "cache/friends.txt"
	bot.HistogramFile = "cache/histogram.png"

	bot.HelpMessage = "Usage:\n!profile <username> [-ftg]\n!compare <user1> <user2> [-ftg]\nFlags: -f (refresh cache), -t (truncate output), -g (plot histogram)"

	bot.AttentionURL = "https://www.101weiqi.com/attionuser/"
	bot.HomeURL = "https://www.101weiqi.com/home/"
	bot.LeaderboardURL = "https://www.101weiqi.com/guan/pop/"
	bot.LoginURL = "https://www.101weiqi.com/login/"
	bot.LoginWQURL = "https://www.101weiqi.com/wq/login/"
	bot.ProfileURL = "https://www.101weiqi.com/u/"

	return nil
}

func main() {
	if err := loadConfig(os.Getenv); err != nil {
		log.Fatal(err)
	}
	if err := bot.Init(); err != nil {
		log.Fatalf("Error initializing bot: %v", err)
	}
	if err := bot.Run(); err != nil {
		log.Fatalf("Error running bot: %v", err)
	}
}
