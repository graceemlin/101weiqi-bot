package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

type interactionResponder interface {
	InteractionRespond(interaction *discordgo.Interaction, resp *discordgo.InteractionResponse, options ...discordgo.RequestOption) error
	InteractionResponseEdit(interaction *discordgo.Interaction, newresp *discordgo.WebhookEdit, options ...discordgo.RequestOption) (*discordgo.Message, error)
	FollowupMessageCreate(interaction *discordgo.Interaction, wait bool, data *discordgo.WebhookParams, options ...discordgo.RequestOption) (*discordgo.Message, error)
}

func interactionUser(i *discordgo.Interaction) *discordgo.User {
	if i == nil {
		return nil
	}
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User
	}
	return i.User
}

func stringOption(data discordgo.ApplicationCommandInteractionData, name string) string {
	opt := data.GetOption(name)
	if opt == nil || opt.Type != discordgo.ApplicationCommandOptionString {
		return ""
	}
	val, _ := opt.Value.(string)
	return val
}

func boolOption(data discordgo.ApplicationCommandInteractionData, name string) bool {
	opt := data.GetOption(name)
	if opt == nil || opt.Type != discordgo.ApplicationCommandOptionBoolean {
		return false
	}
	val, _ := opt.Value.(bool)
	return val
}

func respondEphemeral(responder interactionResponder, i *discordgo.Interaction, content string) {
	capped := truncateDiscordMessage(content, maxDiscordMessageRunes)
	if err := responder.InteractionRespond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         capped,
			Flags:           discordgo.MessageFlagsEphemeral,
			AllowedMentions: noMentions(),
		},
	}); err != nil {
		log.Printf("Error sending ephemeral response: %v", err)
	}
}

func editInteractionResponse(responder interactionResponder, i *discordgo.Interaction, content string, files []*discordgo.File) {
	capped := truncateDiscordMessage(content, maxDiscordMessageRunes)
	if _, err := responder.InteractionResponseEdit(i, &discordgo.WebhookEdit{
		Content:         &capped,
		Files:           files,
		AllowedMentions: noMentions(),
	}); err != nil {
		log.Printf("Error editing interaction response: %v", err)
		if len(files) == 0 {
			return
		}
		fallback := truncateDiscordMessage(content+"\n\nError uploading histogram.", maxDiscordMessageRunes)
		if _, fallbackErr := responder.InteractionResponseEdit(i, &discordgo.WebhookEdit{
			Content:         &fallback,
			AllowedMentions: noMentions(),
		}); fallbackErr != nil {
			log.Printf("Error sending fallback interaction response: %v", fallbackErr)
		}
	}
}

func sendFollowup(responder interactionResponder, i *discordgo.Interaction, content string) {
	capped := truncateDiscordMessage(content, maxDiscordMessageRunes)
	if _, err := responder.FollowupMessageCreate(i, false, &discordgo.WebhookParams{
		Content:         capped,
		AllowedMentions: noMentions(),
	}); err != nil {
		log.Printf("Error sending followup message: %v", err)
	}
}

func (b *Bot) onInteractionCreate(session *discordgo.Session, ic *discordgo.InteractionCreate) {
	b.handlerMu.Lock()
	if b.handlerStopped {
		b.handlerMu.Unlock()
		return
	}
	parentCtx := b.runCtx
	b.handlerWG.Add(1)
	b.handlerMu.Unlock()
	defer b.handlerWG.Done()

	ctx, cancel := b.commandContext(parentCtx)
	defer cancel()
	b.handleInteraction(ctx, session, ic)
}

func (b *Bot) handleInteraction(ctx context.Context, responder interactionResponder, ic *discordgo.InteractionCreate) {
	if responder == nil || ic == nil || ic.Interaction == nil || ic.Type != discordgo.InteractionApplicationCommand {
		return
	}
	user := interactionUser(ic.Interaction)
	if user == nil || user.Bot {
		return
	}
	data, ok := ic.Data.(discordgo.ApplicationCommandInteractionData)
	if !ok {
		return
	}

	switch data.Name {
	case "help":
		respondEphemeral(responder, ic.Interaction, b.cfg.HelpMessage)
	case "profile":
		b.handleProfileCommand(ctx, responder, ic.Interaction, user.ID, data)
	case "compare":
		b.handleCompareCommand(ctx, responder, ic.Interaction, user.ID, data)
	}
}

// prepareCommandLeaderboards validates inputs and gates concurrency before
// deferring the interaction, then fetches leaderboards.
func (b *Bot) prepareCommandLeaderboards(ctx context.Context, responder interactionResponder, i *discordgo.Interaction, userID string, usernames []string, refresh bool) (map[int]string, func(), bool) {
	for _, username := range usernames {
		if err := validateUsername(username); err != nil {
			respondEphemeral(responder, i, "Invalid 101weiqi username.")
			return nil, nil, false
		}
		if username == b.cfg.Username {
			respondEphemeral(responder, i, selfLookupMessage)
			return nil, nil, false
		}
	}
	if !b.acquireCommandSlot() {
		respondEphemeral(responder, i, "Bot is busy. Please try again in a moment.")
		return nil, nil, false
	}
	if remaining, ok := b.checkUserCooldown(userID); !ok {
		b.releaseCommandSlot()
		wait := max(remaining.Round(time.Second), time.Second)
		respondEphemeral(responder, i, fmt.Sprintf("Please wait %v before running another command.", wait))
		return nil, nil, false
	}
	release := b.releaseCommandSlot

	if err := responder.InteractionRespond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		release()
		log.Printf("Error deferring slash interaction: %v", err)
		return nil, nil, false
	}

	if err := b.ensureSession(ctx); err != nil {
		release()
		log.Println("Error refreshing 101weiqi session:", err)
		editInteractionResponse(responder, i, "the cookies aren't cookie-ing, please fix me :(", nil)
		return nil, nil, false
	}

	cached := true
	for _, username := range usernames {
		wasCached, err := b.ensureFriendCached(ctx, username)
		if err != nil {
			release()
			log.Printf("Error preparing profile %q: %v", username, err)
			msg := friendErrorMessage(username, err)
			if len(usernames) > 1 && errors.Is(err, errInvalidProfile) {
				msg += "\nPlease try again with two valid 101weiqi usernames."
			}
			editInteractionResponse(responder, i, msg, nil)
			return nil, nil, false
		}
		cached = cached && wasCached
	}
	if refresh || b.needsLeaderboardRefresh() {
		cached = false
	}

	boards, err := b.concurrentLeaderboardRetrieval(ctx, cached)
	if err != nil {
		release()
		log.Printf("Error retrieving leaderboards: %v", err)
		editInteractionResponse(responder, i, "Error fetching skill test leaderboards. Please try again later.", nil)
		return nil, nil, false
	}
	return boards, release, true
}

func (b *Bot) handleProfileCommand(ctx context.Context, responder interactionResponder, i *discordgo.Interaction, userID string, data discordgo.ApplicationCommandInteractionData) {
	username := stringOption(data, "username")
	boards, release, ok := b.prepareCommandLeaderboards(ctx, responder, i, userID, []string{username}, boolOption(data, "refresh"))
	if !ok {
		return
	}
	defer release()

	formatted, userData := formatProfileStats(username, boards, boolOption(data, "truncate"))
	var files []*discordgo.File
	var note string
	if boolOption(data, "graph") {
		if file, err := b.buildHistogramFile(&userData.userStats, username, FillStandard, 0); err != nil {
			log.Printf("Error generating histogram for %q: %v", username, err)
			note = "Error generating histogram."
		} else {
			files = []*discordgo.File{file}
		}
	}

	editInteractionResponse(responder, i, formatted, files)
	if note != "" {
		sendFollowup(responder, i, note)
	}
}

func (b *Bot) handleCompareCommand(ctx context.Context, responder interactionResponder, i *discordgo.Interaction, userID string, data discordgo.ApplicationCommandInteractionData) {
	user1, user2 := stringOption(data, "user1"), stringOption(data, "user2")
	boards, release, ok := b.prepareCommandLeaderboards(ctx, responder, i, userID, []string{user1, user2}, boolOption(data, "refresh"))
	if !ok {
		return
	}
	defer release()

	formatted, u1Data, u2Data, wins, losses, err := formatComparisonStats(user1, user2, boards, boolOption(data, "truncate"))
	if err != nil {
		log.Printf("Error formatting comparison stats for %q vs %q: %v", user1, user2, err)
		editInteractionResponse(responder, i, "Error formatting skill test comparison.", nil)
		return
	}

	var files []*discordgo.File
	var notes []string
	if boolOption(data, "graph") {
		fill1, fill2 := comparisonFillTypes(wins, losses)
		specs := [2]struct {
			name  string
			stats *[numSkillTestLevels + 1]Statistic
			fill  FillType
		}{
			{user1, &u1Data.userStats, fill1},
			{user2, &u2Data.userStats, fill2},
		}
		for idx, spec := range specs {
			if file, graphErr := b.buildHistogramFile(spec.stats, spec.name, spec.fill, idx+1); graphErr != nil {
				log.Printf("Error generating histogram for %q: %v", spec.name, graphErr)
				notes = append(notes, fmt.Sprintf("Error generating histogram for %s.", spec.name))
			} else {
				files = append(files, file)
			}
		}
	}

	editInteractionResponse(responder, i, formatted, files)
	if len(notes) > 0 {
		sendFollowup(responder, i, strings.Join(notes, "\n"))
	}
}
