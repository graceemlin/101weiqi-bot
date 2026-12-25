package bot

import (
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const (
	maxUsernameRunes       = 128
	maxDiscordMessageRunes = 2000
	redactedValue          = "[REDACTED]"
)

func noMentions() *discordgo.MessageAllowedMentions {
	return &discordgo.MessageAllowedMentions{
		Parse: []discordgo.AllowedMentionType{},
	}
}

func truncateDiscordMessage(content string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(content) <= maxRunes {
		return content
	}

	plainSuffix := "\n..."
	fenceSuffix := "\n...\n```"
	if maxRunes <= utf8.RuneCountInString(plainSuffix) {
		return string([]rune(content)[:maxRunes])
	}

	runes := []rune(content)
	take := func(suffix string) string {
		limit := maxRunes - utf8.RuneCountInString(suffix)
		if limit < 0 {
			limit = 0
		}
		prefix := strings.TrimRight(string(runes[:limit]), "\n")
		return prefix + suffix
	}

	candidate := take(plainSuffix)
	// Close an open triple-backtick fence if truncation cut off its closing marker.
	if strings.Count(candidate, "```")%2 == 1 && maxRunes > utf8.RuneCountInString(fenceSuffix) {
		candidate = take(fenceSuffix)
	}
	return candidate
}

func sendChannelMessage(session discordSender, channelID, content string) error {
	capped := truncateDiscordMessage(content, maxDiscordMessageRunes)
	_, err := session.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Content:         capped,
		AllowedMentions: noMentions(),
	})
	if err != nil {
		log.Printf("Error sending Discord message: %v", err)
	}
	return err
}

func validateUsername(username string) error {
	if username == "" {
		return errors.New("username must not be empty")
	}
	if username == "." || username == ".." {
		return errors.New("username must not be a dot segment")
	}
	if utf8.RuneCountInString(username) > maxUsernameRunes {
		return fmt.Errorf("username exceeds %d characters", maxUsernameRunes)
	}
	for _, r := range username {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("username contains whitespace or control characters")
		}
		switch r {
		case '/', '\\', '?', '#', ':', '`':
			return fmt.Errorf("username contains disallowed character %q", r)
		}
	}
	return nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func redactSecret(val string) string {
	if val == "" {
		return ""
	}
	return redactedValue
}

// String returns a redacted representation of Config with secrets masked.
func (c Config) String() string {
	return fmt.Sprintf(
		"Config{BotToken:%q Username:%q Password:%q CacheDir:%q CacheFile:%q HistogramFile:%q HomeURL:%q LeaderboardURL:%q LoginURL:%q LoginWQURL:%q ProfileURL:%q AttentionURL:%q}",
		redactSecret(c.BotToken), c.Username, redactSecret(c.Password),
		c.CacheDir, c.CacheFile, c.HistogramFile,
		c.HomeURL, c.LeaderboardURL, c.LoginURL, c.LoginWQURL, c.ProfileURL, c.AttentionURL,
	)
}

// LogValue implements slog.LogValuer to mask BotToken and Password in structured logs.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("bot_token", redactSecret(c.BotToken)),
		slog.String("username", c.Username),
		slog.String("password", redactSecret(c.Password)),
		slog.String("cache_dir", c.CacheDir),
		slog.String("cache_file", c.CacheFile),
		slog.String("histogram_file", c.HistogramFile),
	)
}
