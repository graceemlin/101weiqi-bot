package bot

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const (
	maxUsernameRunes       = 128
	maxDiscordMessageRunes = 2000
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
