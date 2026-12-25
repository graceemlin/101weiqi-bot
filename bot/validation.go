package bot

import (
	"log"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const maxDiscordMessageRunes = 2000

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
