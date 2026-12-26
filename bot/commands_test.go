package bot

import (
	"errors"
	"reflect"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type fakeCommandSyncer struct {
	calls    int
	appID    string
	guildID  string
	commands []*discordgo.ApplicationCommand
	err      error
}

func (f *fakeCommandSyncer) ApplicationCommandBulkOverwrite(appID, guildID string, commands []*discordgo.ApplicationCommand, opts ...discordgo.RequestOption) ([]*discordgo.ApplicationCommand, error) {
	for _, opt := range opts {
		if opt == nil {
			panic("nil RequestOption passed to ApplicationCommandBulkOverwrite")
		}
	}
	f.calls++
	f.appID = appID
	f.guildID = guildID
	f.commands = commands
	return commands, f.err
}

func TestSlashCommands_GlobalAndGuildMetadata(t *testing.T) {
	t.Run("global commands set Contexts and IntegrationTypes without deprecated fields", func(t *testing.T) {
		cmds := slashCommands("")
		if len(cmds) != 3 {
			t.Fatalf("len(cmds) = %d, want 3", len(cmds))
		}
		names := []string{cmds[0].Name, cmds[1].Name, cmds[2].Name}
		if names[0] != "profile" || names[1] != "compare" || names[2] != "help" {
			t.Fatalf("names = %v, want [profile compare help]", names)
		}
		for _, cmd := range cmds {
			if cmd.Type != discordgo.ChatApplicationCommand {
				t.Errorf("%s type = %v, want ChatApplicationCommand", cmd.Name, cmd.Type)
			}
			if cmd.DMPermission != nil || cmd.DefaultPermission != nil {
				t.Errorf("%s must not set deprecated DMPermission or DefaultPermission", cmd.Name)
			}
			if cmd.Contexts == nil || len(*cmd.Contexts) != 2 ||
				(*cmd.Contexts)[0] != discordgo.InteractionContextGuild ||
				(*cmd.Contexts)[1] != discordgo.InteractionContextBotDM {
				t.Errorf("%s Contexts = %v, want [Guild, BotDM]", cmd.Name, cmd.Contexts)
			}
			if cmd.IntegrationTypes == nil || len(*cmd.IntegrationTypes) != 1 ||
				(*cmd.IntegrationTypes)[0] != discordgo.ApplicationIntegrationGuildInstall {
				t.Errorf("%s IntegrationTypes = %v, want [GuildInstall]", cmd.Name, cmd.IntegrationTypes)
			}
		}

		// Check /profile options.
		if len(cmds[0].Options) != 4 || cmds[0].Options[0].Name != "username" || !cmds[0].Options[0].Required ||
			cmds[0].Options[0].MinLength == nil || *cmds[0].Options[0].MinLength != 1 || cmds[0].Options[0].MaxLength != maxUsernameRunes {
			t.Errorf("unexpected /profile options: %+v", cmds[0].Options)
		}
		// Check /compare options.
		if len(cmds[1].Options) != 5 || cmds[1].Options[0].Name != "user1" || cmds[1].Options[1].Name != "user2" ||
			!cmds[1].Options[0].Required || !cmds[1].Options[1].Required {
			t.Errorf("unexpected /compare options: %+v", cmds[1].Options)
		}
		// Check /help has no options.
		if len(cmds[2].Options) != 0 {
			t.Errorf("/help options = %+v, want empty", cmds[2].Options)
		}
	})

	t.Run("guild commands omit Contexts and IntegrationTypes", func(t *testing.T) {
		cmds := slashCommands("guild-123")
		for _, cmd := range cmds {
			if cmd.Contexts != nil || cmd.IntegrationTypes != nil {
				t.Errorf("guild command %s must leave Contexts and IntegrationTypes nil", cmd.Name)
			}
		}
	})
}

func TestSlashCommands_ExactDefinition(t *testing.T) {
	minLen := 1
	wantBase := func() []*discordgo.ApplicationCommand {
		return []*discordgo.ApplicationCommand{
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
	}

	wantGlobal := wantBase()
	contexts := []discordgo.InteractionContextType{
		discordgo.InteractionContextGuild,
		discordgo.InteractionContextBotDM,
	}
	integrationTypes := []discordgo.ApplicationIntegrationType{
		discordgo.ApplicationIntegrationGuildInstall,
	}
	for _, cmd := range wantGlobal {
		cmd.Contexts = &contexts
		cmd.IntegrationTypes = &integrationTypes
	}

	if got := slashCommands(""); !reflect.DeepEqual(got, wantGlobal) {
		t.Errorf("slashCommands(\"\") mismatch:\ngot:  %#v\nwant: %#v", got, wantGlobal)
	}
	if got, want := slashCommands("guild-123"), wantBase(); !reflect.DeepEqual(got, want) {
		t.Errorf("slashCommands(\"guild-123\") mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestResolveApplicationID(t *testing.T) {
	sess := &discordgo.Session{State: &discordgo.State{}}
	sess.State.User = &discordgo.User{ID: "state-id"}

	if got := resolveApplicationID(sess, &discordgo.Ready{
		Application: &discordgo.Application{ID: "app-id"},
		User:        &discordgo.User{ID: "ready-user-id"},
	}); got != "app-id" {
		t.Errorf("got %q, want app-id", got)
	}

	if got := resolveApplicationID(sess, &discordgo.Ready{
		User: &discordgo.User{ID: "ready-user-id"},
	}); got != "ready-user-id" {
		t.Errorf("got %q, want ready-user-id", got)
	}

	if got := resolveApplicationID(sess, &discordgo.Ready{}); got != "state-id" {
		t.Errorf("got %q, want state-id", got)
	}
}

func TestSyncCommands(t *testing.T) {
	t.Run("syncs only one time after success across repeated Ready events", func(t *testing.T) {
		b, err := New(Config{GuildID: "guild-9"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		syncer := &fakeCommandSyncer{}
		b.syncCommands(syncer, "app-1")
		b.syncCommands(syncer, "app-1")
		if syncer.calls != 1 || syncer.appID != "app-1" || syncer.guildID != "guild-9" || len(syncer.commands) != 3 {
			t.Errorf("unexpected sync state: %+v", syncer)
		}
	})

	t.Run("retries on next Ready event after transient sync error", func(t *testing.T) {
		b, err := New(Config{GuildID: "guild-9"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		syncer := &fakeCommandSyncer{err: errors.New("temporary Discord error")}
		b.syncCommands(syncer, "app-1")
		if syncer.calls != 1 {
			t.Fatalf("calls after first failure = %d, want 1", syncer.calls)
		}

		syncer.err = nil
		b.syncCommands(syncer, "app-1")
		b.syncCommands(syncer, "app-1")
		if syncer.calls != 2 {
			t.Errorf("calls after retry and extra Ready = %d, want 2", syncer.calls)
		}
	})

	t.Run("skips sync when DisableCommandSync is true", func(t *testing.T) {
		b, err := New(Config{DisableCommandSync: true})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		syncer := &fakeCommandSyncer{}
		b.syncCommands(syncer, "app-1")
		if syncer.calls != 0 {
			t.Errorf("calls = %d, want 0", syncer.calls)
		}
	})
}
