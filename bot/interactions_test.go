package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type recordedAttachment struct {
	name        string
	contentType string
	data        []byte
}

type recordedEdit struct {
	content         string
	allowedMentions *discordgo.MessageAllowedMentions
	files           []recordedAttachment
}

type fakeInteractionResponder struct {
	mu        sync.Mutex
	responses []*discordgo.InteractionResponse
	edits     []recordedEdit
	followups []*discordgo.WebhookParams
	onRespond func(*discordgo.InteractionResponse) error
	onEdit    func(*discordgo.WebhookEdit) error
}

func (f *fakeInteractionResponder) InteractionRespond(_ *discordgo.Interaction, resp *discordgo.InteractionResponse, opts ...discordgo.RequestOption) error {
	for _, opt := range opts {
		if opt == nil {
			panic("nil RequestOption passed to InteractionRespond")
		}
	}
	if f.onRespond != nil {
		if err := f.onRespond(resp); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses = append(f.responses, resp)
	return nil
}

func (f *fakeInteractionResponder) InteractionResponseEdit(_ *discordgo.Interaction, edit *discordgo.WebhookEdit, opts ...discordgo.RequestOption) (*discordgo.Message, error) {
	for _, opt := range opts {
		if opt == nil {
			panic("nil RequestOption passed to InteractionResponseEdit")
		}
	}
	if f.onEdit != nil {
		if err := f.onEdit(edit); err != nil {
			return nil, err
		}
	}
	var content string
	if edit.Content != nil {
		content = *edit.Content
	}
	var attachments []recordedAttachment
	for _, file := range edit.Files {
		raw, err := io.ReadAll(file.Reader)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, recordedAttachment{
			name:        file.Name,
			contentType: file.ContentType,
			data:        raw,
		})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, recordedEdit{
		content:         content,
		allowedMentions: edit.AllowedMentions,
		files:           attachments,
	})
	return &discordgo.Message{Content: content}, nil
}

func (f *fakeInteractionResponder) FollowupMessageCreate(_ *discordgo.Interaction, _ bool, data *discordgo.WebhookParams, opts ...discordgo.RequestOption) (*discordgo.Message, error) {
	for _, opt := range opts {
		if opt == nil {
			panic("nil RequestOption passed to FollowupMessageCreate")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.followups = append(f.followups, data)
	return &discordgo.Message{Content: data.Content}, nil
}

func (f *fakeInteractionResponder) lastContent() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.edits) > 0 {
		return f.edits[len(f.edits)-1].content
	}
	if len(f.responses) > 0 && f.responses[len(f.responses)-1].Data != nil {
		return f.responses[len(f.responses)-1].Data.Content
	}
	return ""
}

func makeSlashInteraction(userID, cmdName string, opts ...*discordgo.ApplicationCommandInteractionDataOption) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{
		Interaction: &discordgo.Interaction{
			ID:        "inter-1",
			AppID:     "app-1",
			Token:     "tok-1",
			ChannelID: "chan-1",
			Type:      discordgo.InteractionApplicationCommand,
			Member:    &discordgo.Member{User: &discordgo.User{ID: userID}},
			Data: discordgo.ApplicationCommandInteractionData{
				Name:        cmdName,
				CommandType: discordgo.ChatApplicationCommand,
				Options:     opts,
			},
		},
	}
}

func strOpt(name, val string) *discordgo.ApplicationCommandInteractionDataOption {
	return &discordgo.ApplicationCommandInteractionDataOption{
		Name:  name,
		Type:  discordgo.ApplicationCommandOptionString,
		Value: val,
	}
}

func boolOpt(name string, val bool) *discordgo.ApplicationCommandInteractionDataOption {
	return &discordgo.ApplicationCommandInteractionDataOption{
		Name:  name,
		Type:  discordgo.ApplicationCommandOptionBoolean,
		Value: val,
	}
}

func assertNoMentions(t *testing.T, am *discordgo.MessageAllowedMentions) {
	t.Helper()
	if am == nil || am.Parse == nil || len(am.Parse) != 0 {
		t.Errorf("AllowedMentions = %#v, want non-nil empty Parse slice", am)
	}
}

func TestHandleInteraction_FilteringAndHelp(t *testing.T) {
	var httpCalls atomic.Int32
	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
	}), false)

	t.Run("ignores nil, non-command, and bot interactions", func(t *testing.T) {
		resp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), resp, nil)
		b.handleInteraction(context.Background(), resp, &discordgo.InteractionCreate{})
		b.handleInteraction(context.Background(), resp, &discordgo.InteractionCreate{
			Interaction: &discordgo.Interaction{Type: discordgo.InteractionPing},
		})
		botIC := makeSlashInteraction("bot-2", "help")
		botIC.Member.User.Bot = true
		b.handleInteraction(context.Background(), resp, botIC)
		if len(resp.responses) != 0 || httpCalls.Load() != 0 {
			t.Errorf("expected ignored interactions; responses=%d calls=%d", len(resp.responses), httpCalls.Load())
		}
	})

	t.Run("/help sends immediate ephemeral response in guild and DM", func(t *testing.T) {
		for _, dm := range []bool{false, true} {
			resp := &fakeInteractionResponder{}
			ic := makeSlashInteraction("user-1", "help")
			if dm {
				ic.Member = nil
				ic.User = &discordgo.User{ID: "dm-user"}
			}
			b.handleInteraction(context.Background(), resp, ic)
			if len(resp.responses) != 1 || len(resp.edits) != 0 {
				t.Fatalf("dm=%v: responses=%d edits=%d, want 1 and 0", dm, len(resp.responses), len(resp.edits))
			}
			r := resp.responses[0]
			if r.Type != discordgo.InteractionResponseChannelMessageWithSource || r.Data == nil ||
				r.Data.Flags != discordgo.MessageFlagsEphemeral || r.Data.Content != "test-help-text" {
				t.Errorf("dm=%v: unexpected /help response: %+v", dm, r)
			}
			assertNoMentions(t, r.Data.AllowedMentions)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("/help made %d HTTP calls, want 0", httpCalls.Load())
		}
	})

	t.Run("re-login failure defers then edits cleanly", func(t *testing.T) {
		resp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile", strOpt("username", "alice")))
		if len(resp.responses) != 1 || resp.responses[0].Type != discordgo.InteractionResponseDeferredChannelMessageWithSource {
			t.Fatalf("expected deferred ack, got %+v", resp.responses)
		}
		if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, "cookies aren't cookie-ing") {
			t.Errorf("expected cookie failure edit, got %+v", resp.edits)
		}
		assertNoMentions(t, resp.edits[0].allowedMentions)
	})
}

func TestHandleInteraction_ProfileOrchestration(t *testing.T) {
	t.Run("rejects self-lookup and invalid username ephemerally before deferring", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		for _, tc := range []struct {
			name    string
			user    string
			wantSub string
		}{
			{"self lookup", "botaccount", "101weiqi.com/guan/"},
			{"dot traversal", "..", "Invalid 101weiqi username"},
			{"backtick", "bad`name", "Invalid 101weiqi username"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := &fakeInteractionResponder{}
				b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile", strOpt("username", tc.user)))
				if len(resp.responses) != 1 || len(resp.edits) != 0 {
					t.Fatalf("responses=%d edits=%d, want 1 and 0", len(resp.responses), len(resp.edits))
				}
				if resp.responses[0].Data.Flags != discordgo.MessageFlagsEphemeral || !strings.Contains(resp.responses[0].Data.Content, tc.wantSub) {
					t.Errorf("unexpected response: %+v", resp.responses[0].Data)
				}
				assertNoMentions(t, resp.responses[0].Data.AllowedMentions)
			})
		}
		if httpCalls.Load() != 0 {
			t.Errorf("pre-defer validation made %d HTTP calls, want 0", httpCalls.Load())
		}
	})

	t.Run("defers before network I/O and attaches PNG histogram on graph=true", func(t *testing.T) {
		var deferred atomic.Bool
		var leaderboardHits atomic.Int32
		var sawHTTPBeforeDefer atomic.Bool

		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !deferred.Load() {
				sawHTTPBeforeDefer.Store(true)
			}
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"alice", a b c d e 10, g 30,`)
				return
			}
			http.NotFound(w, r)
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, "stale-cache")

		resp := &fakeInteractionResponder{
			onRespond: func(r *discordgo.InteractionResponse) error {
				if r.Type == discordgo.InteractionResponseDeferredChannelMessageWithSource {
					deferred.Store(true)
				}
				return nil
			},
		}
		ic := makeSlashInteraction("user-1", "profile",
			strOpt("username", "alice"),
			boolOpt("refresh", true),
			boolOpt("graph", true),
		)
		b.handleInteraction(context.Background(), resp, ic)

		if sawHTTPBeforeDefer.Load() {
			t.Error("HTTP request ran before InteractionResponseDeferredChannelMessageWithSource")
		}
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("leaderboard hits = %d, want %d", leaderboardHits.Load(), numSkillTestLevels)
		}
		if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, "10/10") {
			t.Fatalf("unexpected edits: %+v", resp.edits)
		}
		assertNoMentions(t, resp.edits[0].allowedMentions)
		if len(resp.edits[0].files) != 1 || resp.edits[0].files[0].name != "alice_histogram.png" || resp.edits[0].files[0].contentType != "image/png" {
			t.Fatalf("unexpected files: %+v", resp.edits[0].files)
		}
		if _, err := png.Decode(bytes.NewReader(resp.edits[0].files[0].data)); err != nil {
			t.Errorf("attached histogram is not valid PNG: %v", err)
		}
		if len(resp.followups) != 0 {
			t.Errorf("unexpected followups: %+v", resp.followups)
		}
	})

	t.Run("attachment edit failure falls back to text-only edit", func(t *testing.T) {
		b := setupHandlerBot(t, http.NotFoundHandler(), true)
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 25,`)

		var editAttempts atomic.Int32
		resp := &fakeInteractionResponder{
			onEdit: func(edit *discordgo.WebhookEdit) error {
				if editAttempts.Add(1) == 1 && len(edit.Files) > 0 {
					return errors.New("payload too large")
				}
				return nil
			},
		}
		b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile",
			strOpt("username", "alice"), boolOpt("truncate", true), boolOpt("graph", true)))

		if editAttempts.Load() != 2 {
			t.Fatalf("edit attempts = %d, want 2", editAttempts.Load())
		}
		if len(resp.edits) != 1 || len(resp.edits[0].files) != 0 ||
			!strings.Contains(resp.edits[0].content, "Skill Test Results: alice") ||
			!strings.Contains(resp.edits[0].content, "Error uploading histogram.") {
			t.Fatalf("unexpected fallback edit: %+v", resp.edits)
		}
		assertNoMentions(t, resp.edits[0].allowedMentions)
	})

	t.Run("busy rejection does not trigger user cooldown", func(t *testing.T) {
		now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
		b := setupHandlerBot(t, http.NotFoundHandler(), true)
		b.cfg.CommandCooldown = 10 * time.Second
		b.cmdSem = make(chan struct{}, 1)
		b.now = func() time.Time { return now }
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 20,`)

		// Hold the single slot so the user gets a busy reply.
		b.cmdSem <- struct{}{}
		busyResp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), busyResp, makeSlashInteraction("user-1", "profile", strOpt("username", "alice"), boolOpt("truncate", true)))
		if !strings.Contains(busyResp.lastContent(), "Bot is busy") {
			t.Fatalf("expected busy reply, got %q", busyResp.lastContent())
		}

		// Release slot; the same user runs immediately without cooldown rejection.
		<-b.cmdSem
		okResp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), okResp, makeSlashInteraction("user-1", "profile", strOpt("username", "alice"), boolOpt("truncate", true)))
		if len(okResp.edits) != 1 || !strings.Contains(okResp.edits[0].content, "Skill Test Results: alice") {
			t.Fatalf("expected immediate retry to succeed after busy, got responses=%+v edits=%+v", okResp.responses, okResp.edits)
		}
	})

	t.Run("graph render error still edits stats and sends followup note", func(t *testing.T) {
		b := setupHandlerBot(t, http.NotFoundHandler(), true)
		b.cfg.HistogramFile = filepath.Join(t.TempDir(), "bad.bmp")
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 25,`)

		resp := &fakeInteractionResponder{}
		ic := makeSlashInteraction("user-1", "profile", strOpt("username", "alice"), boolOpt("graph", true))
		b.handleInteraction(context.Background(), resp, ic)

		if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, "Skill Test Results: alice") || len(resp.edits[0].files) != 0 {
			t.Fatalf("expected stats edit without files, got %+v", resp.edits)
		}
		if len(resp.followups) != 1 || !strings.Contains(resp.followups[0].Content, "Error generating histogram") {
			t.Fatalf("expected histogram error followup, got %+v", resp.followups)
		}
		assertNoMentions(t, resp.followups[0].AllowedMentions)
	})
}

func TestHandleInteraction_CompareOrchestration(t *testing.T) {
	t.Run("compares two users and attaches two distinct PNG histograms with graph=true", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/alice/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-a", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="101"></span><input name="csrfmiddlewaretoken" value="mid-a">`)
			case r.URL.Path == "/u/bob/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-b", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-b">`)
			case r.URL.Path == "/attionuser/":
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				fmt.Fprint(w, `"alice", a b c d e 10, g 20, "bob", a b c d e 9, g 35,`)
			default:
				http.NotFound(w, r)
			}
		}), true)

		resp := &fakeInteractionResponder{}
		ic := makeSlashInteraction("user-1", "compare",
			strOpt("user1", "alice"),
			strOpt("user2", "bob"),
			boolOpt("truncate", true),
			boolOpt("graph", true),
		)
		b.handleInteraction(context.Background(), resp, ic)

		if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, "+ Wins: 22") {
			t.Fatalf("unexpected compare edit: %+v", resp.edits)
		}
		assertNoMentions(t, resp.edits[0].allowedMentions)
		if len(resp.edits[0].files) != 2 {
			t.Fatalf("got %d files, want 2", len(resp.edits[0].files))
		}
		if resp.edits[0].files[0].name != "alice_1_histogram.png" || resp.edits[0].files[1].name != "bob_2_histogram.png" {
			t.Errorf("filenames = (%q, %q), want (alice_1_histogram.png, bob_2_histogram.png)",
				resp.edits[0].files[0].name, resp.edits[0].files[1].name)
		}
		for i, f := range resp.edits[0].files {
			if _, err := png.Decode(bytes.NewReader(f.data)); err != nil {
				t.Errorf("file %d is not a valid PNG: %v", i, err)
			}
		}
		if bytes.Equal(resp.edits[0].files[0].data, resp.edits[0].files[1].data) {
			t.Error("expected distinct histograms for winner and loser")
		}
	})

	t.Run("tie comparison attaches two valid PNG histograms and handles graph render error", func(t *testing.T) {
		b := setupHandlerBot(t, http.NotFoundHandler(), true)
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache alice: %v", err)
		}
		if err := b.addToFriendCache("bob", "202"); err != nil {
			t.Fatalf("addToFriendCache bob: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 20, "bob", a b c d e 10, g 20,`)

		respTie := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), respTie, makeSlashInteraction("user-1", "compare",
			strOpt("user1", "alice"), strOpt("user2", "bob"), boolOpt("truncate", true), boolOpt("graph", true)))
		if len(respTie.edits) != 1 || !strings.Contains(respTie.edits[0].content, "! Ties: 22") || len(respTie.edits[0].files) != 2 {
			t.Fatalf("unexpected tie compare edit: %+v", respTie.edits)
		}
		for i, f := range respTie.edits[0].files {
			if _, err := png.Decode(bytes.NewReader(f.data)); err != nil {
				t.Errorf("tie file %d invalid PNG: %v", i, err)
			}
		}

		b.cfg.HistogramFile = filepath.Join(t.TempDir(), "bad.bmp")
		respErr := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), respErr, makeSlashInteraction("user-1", "compare",
			strOpt("user1", "alice"), strOpt("user2", "bob"), boolOpt("truncate", true), boolOpt("graph", true)))
		if len(respErr.edits) != 1 || !strings.Contains(respErr.edits[0].content, "Skill Test Comparison: alice vs bob") || len(respErr.edits[0].files) != 0 {
			t.Fatalf("expected stats edit without files on render error, got %+v", respErr.edits)
		}
		if len(respErr.followups) != 1 || !strings.Contains(respErr.followups[0].Content, "Error generating histogram for alice.") ||
			!strings.Contains(respErr.followups[0].Content, "Error generating histogram for bob.") {
			t.Fatalf("expected histogram error followup for both users, got %+v", respErr.followups)
		}
		assertNoMentions(t, respErr.followups[0].AllowedMentions)
	})
}
