package bot

import (
	"log"

	"github.com/bwmarrin/discordgo"
)

type commandSyncer interface {
	ApplicationCommandBulkOverwrite(appID, guildID string, commands []*discordgo.ApplicationCommand, options ...discordgo.RequestOption) ([]*discordgo.ApplicationCommand, error)
}

func slashCommands(guildID string) []*discordgo.ApplicationCommand {
	minLen := 1
	cmds := []*discordgo.ApplicationCommand{
		{
			Type:        discordgo.ChatApplicationCommand,
			Name:        "profile",
			Description: "Show 101weiqi skill test results for a user",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "username",
					Description: "101weiqi username",
					Required:    true,
					MinLength:   &minLen,
					MaxLength:   maxUsernameRunes,
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "refresh",
					Description: "Force a fresh fetch of all skill test leaderboards",
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "truncate",
					Description: "Show only the summary without per-level rows",
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "graph",
					Description: "Attach a completion-time histogram",
				},
			},
		},
		{
			Type:        discordgo.ChatApplicationCommand,
			Name:        "compare",
			Description: "Compare 101weiqi skill test results for two users",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "user1",
					Description: "First 101weiqi username",
					Required:    true,
					MinLength:   &minLen,
					MaxLength:   maxUsernameRunes,
				},
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "user2",
					Description: "Second 101weiqi username",
					Required:    true,
					MinLength:   &minLen,
					MaxLength:   maxUsernameRunes,
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "refresh",
					Description: "Force a fresh fetch of all skill test leaderboards",
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "truncate",
					Description: "Show only the summary without per-level rows",
				},
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        "graph",
					Description: "Attach completion-time histograms for both users",
				},
			},
		},
		{
			Type:        discordgo.ChatApplicationCommand,
			Name:        "help",
			Description: "Show bot commands and usage",
		},
	}

	if guildID == "" {
		contexts := []discordgo.InteractionContextType{
			discordgo.InteractionContextGuild,
			discordgo.InteractionContextBotDM,
		}
		integrationTypes := []discordgo.ApplicationIntegrationType{
			discordgo.ApplicationIntegrationGuildInstall,
		}
		for _, cmd := range cmds {
			cmd.Contexts = &contexts
			cmd.IntegrationTypes = &integrationTypes
		}
	}
	return cmds
}

func resolveApplicationID(session *discordgo.Session, ready *discordgo.Ready) string {
	if ready != nil {
		if ready.Application != nil && ready.Application.ID != "" {
			return ready.Application.ID
		}
		if ready.User != nil && ready.User.ID != "" {
			return ready.User.ID
		}
	}
	if session != nil && session.State != nil && session.State.User != nil {
		return session.State.User.ID
	}
	return ""
}

func (b *Bot) onReady(session *discordgo.Session, ready *discordgo.Ready) {
	b.syncCommands(session, resolveApplicationID(session, ready))
}

func (b *Bot) syncCommands(syncer commandSyncer, appID string) {
	if b.cfg.DisableCommandSync || syncer == nil {
		return
	}
	if appID == "" {
		log.Println("Warning: skipping slash command sync because application ID is empty")
		return
	}
	b.commandSyncMu.Lock()
	defer b.commandSyncMu.Unlock()
	if b.commandsSynced {
		return
	}
	cmds := slashCommands(b.cfg.GuildID)
	if _, err := syncer.ApplicationCommandBulkOverwrite(appID, b.cfg.GuildID, cmds); err != nil {
		log.Printf("Error syncing slash commands: %v", err)
		return
	}
	b.commandsSynced = true
}
