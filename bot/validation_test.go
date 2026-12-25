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
	resp := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile", strOpt("username", "@everyone")))

	if len(resp.edits) != 1 {
		t.Fatalf("got %d edits, want 1", len(resp.edits))
	}
	am := resp.edits[0].allowedMentions
	if am == nil {
		t.Fatal("AllowedMentions = nil, want non-nil")
	}
	if am.Parse == nil || len(am.Parse) != 0 {
		t.Errorf("AllowedMentions.Parse = %#v, want non-nil empty slice", am.Parse)
	}
}

func TestValidateUsername(t *testing.T) {
	valid := []string{"alice", "围棋123", "a.b_c-1", strings.Repeat("a", maxUsernameRunes)}
	for _, u := range valid {
		if err := validateUsername(u); err != nil {
			t.Errorf("validateUsername(%q) unexpected error: %v", u, err)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"a/b",
		`a\b`,
		"a?b",
		"a#b",
		"a:b",
		"a`b",
		"a b",
		"a\nb",
		"a\x00b",
		"a\x7fb",
		strings.Repeat("x", maxUsernameRunes+1),
	}
	for _, u := range invalid {
		if err := validateUsername(u); err == nil {
			t.Errorf("validateUsername(%q) = nil, want error", u)
		}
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

func TestHandleInteraction_BotAuthorAndPreSessionValidation(t *testing.T) {
	var httpCalls atomic.Int32
	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}), false)

	t.Run("ignores bot authors", func(t *testing.T) {
		ic := makeSlashInteraction("other-bot", "help")
		ic.Member.User.Bot = true
		resp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), resp, ic)
		if len(resp.responses) != 0 || len(resp.edits) != 0 || httpCalls.Load() != 0 {
			t.Errorf("bot interaction was not ignored: responses=%d edits=%d calls=%d",
				len(resp.responses), len(resp.edits), httpCalls.Load())
		}
	})

	t.Run("validates options and username before deferring or ensureSession", func(t *testing.T) {
		cases := []*discordgo.InteractionCreate{
			makeSlashInteraction("user-1", "profile"),
			makeSlashInteraction("user-1", "profile", strOpt("username", "..")),
			makeSlashInteraction("user-1", "compare", strOpt("user1", "a/b"), strOpt("user2", "c")),
			makeSlashInteraction("user-1", "compare", strOpt("user1", "botaccount"), strOpt("user2", "c")),
		}
		for i, ic := range cases {
			resp := &fakeInteractionResponder{}
			b.handleInteraction(context.Background(), resp, ic)
			if len(resp.responses) != 1 || len(resp.edits) != 0 || resp.responses[0].Data.Flags != discordgo.MessageFlagsEphemeral {
				t.Errorf("case %d: responses=%+v edits=%+v, want 1 ephemeral response", i, resp.responses, resp.edits)
			}
			if httpCalls.Load() != 0 {
				t.Errorf("case %d made %d HTTP calls, want 0", i, httpCalls.Load())
			}
		}
	})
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
