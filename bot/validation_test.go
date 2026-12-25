package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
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

	t.Run("validates args and username before ensureSession", func(t *testing.T) {
		for _, cmd := range []string{"!profile", "!profile ..", "!profile alice -ffx", "!compare a/b c"} {
			s := &fakeSender{}
			b.handleMessage(s, "bot-id", makeMessage("user-1", cmd))
			if len(s.messages) != 1 {
				t.Errorf("%q sent %d messages (%v), want 1", cmd, len(s.messages), s.messages)
			}
			if httpCalls.Load() != 0 {
				t.Errorf("%q made %d HTTP calls, want 0", cmd, httpCalls.Load())
			}
		}
	})
}

func TestValidateUsername(t *testing.T) {
	valid := []string{"alice", "围棋123", "a.b_c-1", strings.Repeat("a", maxUsernameRunes)}
	for _, u := range valid {
		if err := validateUsername(u); err != nil {
			t.Errorf("validateUsername(%q) unexpected error: %v", u, err)
		}
	}

	invalid := []string{
		"", ".", "..", "a/b", `a\b`, "a?b", "a#b", "a:b", "a`b", "a b", "a\nb", "a\x00b", "a\x7fb",
		strings.Repeat("x", maxUsernameRunes+1),
	}
	for _, u := range invalid {
		if err := validateUsername(u); err == nil {
			t.Errorf("validateUsername(%q) = nil, want error", u)
		}
	}
}

func TestFetchProfilePage_PathAndNumericUserIDChecks(t *testing.T) {
	t.Run("rejects redirect to unexpected profile path", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/u/alice/" {
				http.Redirect(w, r, "/home/", http.StatusFound)
				return
			}
			fmt.Fprint(w, `<span class="staruser" userid="999"></span>`)
		}), true)

		_, err := b.fetchProfilePage(context.Background(), "alice")
		if !errors.Is(err, errProfileNotFound) {
			t.Fatalf("err = %v, want errProfileNotFound on redirect to /home/", err)
		}
	})

	t.Run("ignores non-digit userid attribute", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<span class="staruser" userid="12:bad"></span>`)
		}), true)

		page, err := b.fetchProfilePage(context.Background(), "alice")
		if err != nil {
			t.Fatalf("fetchProfilePage(): %v", err)
		}
		if page.userID != "" {
			t.Errorf("userID = %q, want empty for non-digit attribute", page.userID)
		}
	})
}

func TestConfig_RedactsSecretsInStringAndSlog(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BotToken = "super-secret-token"
	cfg.Username = "myuser"
	cfg.Password = "super-secret-pass"

	str := cfg.String()
	for _, secret := range []string{"super-secret-token", "super-secret-pass"} {
		if strings.Contains(str, secret) {
			t.Errorf("Config.String() leaked secret %q: %s", secret, str)
		}
	}
	if !strings.Contains(str, redactedValue) || !strings.Contains(str, "myuser") {
		t.Errorf("Config.String() unexpected output: %s", str)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("startup", "cfg", cfg)
	logged := buf.String()
	for _, secret := range []string{"super-secret-token", "super-secret-pass"} {
		if strings.Contains(logged, secret) {
			t.Errorf("slog output leaked secret %q: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, redactedValue) {
		t.Errorf("slog output missing redaction marker: %s", logged)
	}
}
