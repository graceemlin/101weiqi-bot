package bot

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

func TestAllowedMentions_NonNilEmptySlice(t *testing.T) {
	b := setupHandlerBot(t, http.NotFoundHandler(), true)
	sender := &fakeSender{}
	b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile @everyone"))

	if len(sender.sends) != 1 {
		t.Fatalf("got %d sends, want 1", len(sender.sends))
	}
	am := sender.sends[0].AllowedMentions
	if am == nil {
		t.Fatal("AllowedMentions = nil, want non-nil")
	}
	if am.Parse == nil || len(am.Parse) != 0 {
		t.Errorf("AllowedMentions.Parse = %#v, want non-nil empty slice", am.Parse)
	}
}

func TestTruncateDiscordMessage(t *testing.T) {
	short := "hello world"
	if got := truncateDiscordMessage(short, 2000); got != short {
		t.Errorf("short message changed: %q", got)
	}

	plain := strings.Repeat("a", 2500)
	gotPlain := truncateDiscordMessage(plain, 2000)
	if utf8.RuneCountInString(gotPlain) > 2000 {
		t.Errorf("plain rune count = %d, want <= 2000", utf8.RuneCountInString(gotPlain))
	}

	fenced := "```diff\n" + strings.Repeat("line\n", 500) + "```"
	gotFenced := truncateDiscordMessage(fenced, 2000)
	if utf8.RuneCountInString(gotFenced) > 2000 {
		t.Errorf("fenced rune count = %d, want <= 2000", utf8.RuneCountInString(gotFenced))
	}
	if !strings.HasSuffix(gotFenced, "```") || strings.Count(gotFenced, "```")%2 != 0 {
		t.Errorf("truncated code block did not close fence: tail=%q", gotFenced[len(gotFenced)-20:])
	}
}

func TestHandleMessage_IgnoresBotAuthors(t *testing.T) {
	var httpCalls atomic.Int32
	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}), false)

	msg := &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ChannelID: "chan-1",
			Author:    &discordgo.User{ID: "other-bot", Bot: true},
			Content:   "!help",
		},
	}
	sender := &fakeSender{}
	b.handleMessage(sender, "bot-id", msg)
	if len(sender.messages) != 0 || httpCalls.Load() != 0 {
		t.Errorf("bot message was not ignored: msgs=%v calls=%d", sender.messages, httpCalls.Load())
	}
}
