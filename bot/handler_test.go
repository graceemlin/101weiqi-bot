package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type fakeSender struct {
	mu       sync.Mutex
	messages []string
	sends    []*discordgo.MessageSend
	files    []sentFile
}

type sentFile struct {
	channelID string
	name      string
	size      int
}

func (f *fakeSender) ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, data.Content)
	f.sends = append(f.sends, data)
	return &discordgo.Message{ChannelID: channelID, Content: data.Content}, nil
}

func (f *fakeSender) ChannelFileSend(channelID, name string, r io.Reader, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, sentFile{channelID: channelID, name: name, size: len(data)})
	return &discordgo.Message{ChannelID: channelID}, nil
}

func makeMessage(authorID, content string) *discordgo.MessageCreate {
	return &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ChannelID: "chan-1",
			Author:    &discordgo.User{ID: authorID},
			Content:   content,
		},
	}
}

func setupHandlerBot(t *testing.T, handler http.Handler, loggedIn bool) *Bot {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	if loggedIn {
		u, err := url.Parse(srv.URL + "/home/")
		if err != nil {
			t.Fatalf("url.Parse: %v", err)
		}
		jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "active-session", Path: "/"}})
	}

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	b, err := New(Config{
		Username:       "botaccount",
		Password:       "secret",
		HelpMessage:    "test-help-text",
		CacheDir:       cacheDir,
		CacheFile:      filepath.Join(cacheDir, "friends.txt"),
		HistogramFile:  filepath.Join(cacheDir, "histogram.png"),
		HomeURL:        srv.URL + "/home/",
		LoginURL:       srv.URL + "/login/",
		LoginWQURL:     srv.URL + "/wq/login/",
		ProfileURL:     srv.URL + "/u/",
		AttentionURL:   srv.URL + "/attionuser/",
		LeaderboardURL: srv.URL + "/guan/pop/",
		HTTPClient:     &http.Client{Jar: jar},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	b.sleep = func(time.Duration) {}
	return b
}

func seedCachedLeaderboards(t *testing.T, b *Bot, content string) {
	t.Helper()
	friendEpoch := b.currentFriendEpoch()
	b.skillTestCacheMu.Lock()
	defer b.skillTestCacheMu.Unlock()
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		b.skillTestCaches[lvl] = content
	}
	b.leaderboardEpoch = friendEpoch
}

func TestHandleMessage_FilteringAndSessionGuards(t *testing.T) {
	var httpCalls atomic.Int32
	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
	}), false)

	t.Run("ignores own messages", func(t *testing.T) {
		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("bot-id", "!help"))
		if len(sender.messages) != 0 || httpCalls.Load() != 0 {
			t.Errorf("expected no replies or HTTP calls for bot's own message; got msgs=%v calls=%d", sender.messages, httpCalls.Load())
		}
	})

	t.Run("ignores unrelated chat without triggering login", func(t *testing.T) {
		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "hello everyone"))
		if len(sender.messages) != 0 || httpCalls.Load() != 0 {
			t.Errorf("expected unrelated message to make 0 replies and 0 HTTP calls; got msgs=%v calls=%d", sender.messages, httpCalls.Load())
		}
	})

	t.Run("!help succeeds without 101weiqi session", func(t *testing.T) {
		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!help"))
		if len(sender.messages) != 1 || sender.messages[0] != "test-help-text" {
			t.Errorf("messages = %v, want [test-help-text]", sender.messages)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("!help should not hit 101weiqi; got %d HTTP calls", httpCalls.Load())
		}
	})

	t.Run("re-login failure replies cleanly instead of crashing", func(t *testing.T) {
		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "cookies aren't cookie-ing") {
			t.Errorf("expected cookie failure reply, got %v", sender.messages)
		}
	})
}

func TestHandleMessage_ProfileOrchestration(t *testing.T) {
	t.Run("disallows self-lookup without HTTP call", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile botaccount"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "101weiqi.com/guan/") {
			t.Errorf("expected self-lookup warning, got %v", sender.messages)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("self-lookup should not make HTTP calls, got %d", httpCalls.Load())
		}
	})

	t.Run("cached user with extra spaces uses cache without panic or HTTP calls", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 25,`)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile   alice   "))
		if httpCalls.Load() != 0 {
			t.Errorf("cached profile lookup made %d HTTP calls, want 0", httpCalls.Load())
		}
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "Skill Test Results: alice") {
			t.Errorf("unexpected messages: %v", sender.messages)
		}
	})

	t.Run("-f refreshes leaderboards and -g uploads histogram", func(t *testing.T) {
		var leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -fg"))
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("leaderboard hits = %d, want %d", leaderboardHits.Load(), numSkillTestLevels)
		}
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[0], "Fetching updated") || !strings.Contains(sender.messages[1], "10/10") {
			t.Errorf("unexpected messages: %v", sender.messages)
		}
		if len(sender.files) != 1 || sender.files[0].size == 0 || sender.files[0].name != "histogram.png" {
			t.Errorf("expected 1 non-empty histogram.png upload, got %+v", sender.files)
		}
	})

	t.Run("invalid and duplicate flags report both errors without HTTP calls", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -ffx"))
		joined := strings.Join(sender.messages, "\n")
		for _, want := range []string{"Usage: !profile", "Valid flags only", "Duplicate flags"} {
			if !strings.Contains(joined, want) {
				t.Errorf("flag error reply missing %q: %v", want, sender.messages)
			}
		}
		if httpCalls.Load() != 0 {
			t.Errorf("bad flags should not make HTTP calls, got %d", httpCalls.Load())
		}
	})

	t.Run("friend failure aborts and does not pollute friend cache", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/u/newuser/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="999"></span><input name="csrfmiddlewaretoken" value="mid-1">`)
			case "/attionuser/":
				http.Error(w, "upstream error", http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile newuser"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "Error adding newuser to friends list") {
			t.Errorf("expected friend failure reply, got %v", sender.messages)
		}
		if _, cached := b.getUserIDFromFriendCache("newuser"); cached {
			t.Errorf("newuser should NOT be cached when friending failed")
		}
	})

	t.Run("leaderboard failure replies gracefully without crashing", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream down", http.StatusBadGateway)
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -f"))
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[1], "Error fetching skill test leaderboards") {
			t.Errorf("expected leaderboard error reply, got %v", sender.messages)
		}
	})

	t.Run("uncached user validates, friends, caches, and refreshes leaderboards", func(t *testing.T) {
		var profileGets, friendPosts, leaderboardHits atomic.Int32
		var formMu sync.Mutex
		var gotUserID, gotAttion, gotCSRF string
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/bob/":
				profileGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-bob", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-bob">`)
			case r.URL.Path == "/attionuser/":
				friendPosts.Add(1)
				if err := r.ParseForm(); err == nil {
					formMu.Lock()
					gotUserID = r.FormValue("userid")
					gotAttion = r.FormValue("attion")
					gotCSRF = r.FormValue("csrfmiddlewaretoken")
					formMu.Unlock()
				}
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"bob", a b c d e 10, g 25,`)
			default:
				http.NotFound(w, r)
			}
		}), true)
		seedCachedLeaderboards(t, b, "stale-without-bob")

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile bob -t"))
		if profileGets.Load() != 1 {
			t.Errorf("profile GET count = %d, want 1", profileGets.Load())
		}
		if friendPosts.Load() != 1 {
			t.Errorf("friend POST count = %d, want 1", friendPosts.Load())
		}
		formMu.Lock()
		uid, attion, csrf := gotUserID, gotAttion, gotCSRF
		formMu.Unlock()
		if uid != "202" || attion != "1" || csrf != "mid-bob" {
			t.Errorf("friend POST form = (userid=%q, attion=%q, csrf=%q), want (202, 1, mid-bob)", uid, attion, csrf)
		}
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("leaderboard hits = %d, want %d", leaderboardHits.Load(), numSkillTestLevels)
		}
		if id, ok := b.getUserIDFromFriendCache("bob"); !ok || id != "202" {
			t.Errorf("bob cache entry = (%q, %v), want (202, true)", id, ok)
		}
		if len(sender.messages) != 2 || sender.messages[0] != "Fetching Skill Test Results for bob." || !strings.Contains(sender.messages[1], "Skill Test Results: bob") {
			t.Errorf("unexpected messages: %v", sender.messages)
		}
	})

	t.Run("missing profile aborts without friending or fetching leaderboards", func(t *testing.T) {
		var profileGets, friendPosts, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/ghost/":
				profileGets.Add(1)
				http.NotFound(w, r)
			case r.URL.Path == "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, "")
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!profile ghost"))
		if profileGets.Load() != 1 || friendPosts.Load() != 0 || leaderboardHits.Load() != 0 {
			t.Errorf("HTTP counts = (profile=%d, friend=%d, leaderboard=%d), want (1, 0, 0)",
				profileGets.Load(), friendPosts.Load(), leaderboardHits.Load())
		}
		wantMsg := `101weiqi profile for the user "ghost" not found. Please check spelling/capitalization.`
		if len(sender.messages) != 1 || sender.messages[0] != wantMsg {
			t.Errorf("messages = %v, want [%q]", sender.messages, wantMsg)
		}
		if _, cached := b.getUserIDFromFriendCache("ghost"); cached {
			t.Errorf("ghost must not be cached when profile lookup failed")
		}
	})
}

func TestHandleMessage_CompareOrchestration(t *testing.T) {
	t.Run("uncached second user is friended and refreshes leaderboards", func(t *testing.T) {
		var profileGets, friendPostCount, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/bob/":
				profileGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-bob", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-bob">`)
			case r.URL.Path == "/attionuser/":
				friendPostCount.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"alice", a b c d e 10, g 20, "bob", a b c d e 9, g 25,`)
			default:
				http.NotFound(w, r)
			}
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, "stale-without-bob")

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice bob -t"))
		if profileGets.Load() != 1 {
			t.Errorf("profile GET count = %d, want 1", profileGets.Load())
		}
		if friendPostCount.Load() != 1 {
			t.Errorf("friend POST count = %d, want 1", friendPostCount.Load())
		}
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("expected fresh leaderboard fetch when second user is uncached; got %d hits", leaderboardHits.Load())
		}
		if id, ok := b.getUserIDFromFriendCache("bob"); !ok || id != "202" {
			t.Errorf("bob cache entry = (%q, %v), want (202, true)", id, ok)
		}
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[1], "+ Wins: 22") {
			t.Errorf("unexpected comparison reply: %v", sender.messages)
		}
	})

	t.Run("two distinct uncached users make one profile GET each", func(t *testing.T) {
		var aliceGets, bobGets, friendPostCount atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/alice/":
				aliceGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-alice", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="101"></span><input name="csrfmiddlewaretoken" value="mid-alice">`)
			case r.URL.Path == "/u/bob/":
				bobGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-bob", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-bob">`)
			case r.URL.Path == "/attionuser/":
				friendPostCount.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				fmt.Fprint(w, `"alice", a b c d e 10, g 20, "bob", a b c d e 9, g 25,`)
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice bob -t"))
		if aliceGets.Load() != 1 || bobGets.Load() != 1 || friendPostCount.Load() != 2 {
			t.Errorf("HTTP counts = (alice=%d, bob=%d, posts=%d), want (1, 1, 2)", aliceGets.Load(), bobGets.Load(), friendPostCount.Load())
		}
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[1], "+ Wins: 22") {
			t.Errorf("unexpected comparison reply: %v", sender.messages)
		}
	})

	t.Run("same uncached username twice friends once and refreshes leaderboards", func(t *testing.T) {
		var profileGets, friendPostCount, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/bob/":
				profileGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-bob", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-bob">`)
			case r.URL.Path == "/attionuser/":
				friendPostCount.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"bob", a b c d e 10, g 25,`)
			default:
				http.NotFound(w, r)
			}
		}), true)
		seedCachedLeaderboards(t, b, "stale-without-bob")

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare bob bob -t"))
		if profileGets.Load() != 1 {
			t.Errorf("profile GET count = %d, want 1", profileGets.Load())
		}
		if friendPostCount.Load() != 1 {
			t.Errorf("friend POST count = %d, want 1", friendPostCount.Load())
		}
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("leaderboard hits = %d, want %d", leaderboardHits.Load(), numSkillTestLevels)
		}
		if id, ok := b.getUserIDFromFriendCache("bob"); !ok || id != "202" {
			t.Errorf("bob cache entry = (%q, %v), want (202, true)", id, ok)
		}
		if len(sender.messages) != 2 || sender.messages[0] != "Fetching Skill Test Comparison for bob vs bob." || !strings.Contains(sender.messages[1], "! Ties: 22") {
			t.Errorf("unexpected comparison reply: %v", sender.messages)
		}
	})

	t.Run("same cached username twice uses cached leaderboards without HTTP calls", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 20,`)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice alice -t"))
		if httpCalls.Load() != 0 {
			t.Errorf("cached self-comparison made %d HTTP calls, want 0", httpCalls.Load())
		}
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "! Ties: 22") {
			t.Errorf("unexpected comparison reply: %v", sender.messages)
		}
	})

	t.Run("disallows self-lookup for either user without HTTP calls", func(t *testing.T) {
		tests := []struct {
			name    string
			command string
		}{
			{name: "first user is bot account", command: "!compare botaccount alice"},
			{name: "second user is bot account", command: "!compare alice botaccount"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var httpCalls atomic.Int32
				b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					httpCalls.Add(1)
				}), true)
				if err := b.addToFriendCache("alice", "101"); err != nil {
					t.Fatalf("addToFriendCache: %v", err)
				}

				sender := &fakeSender{}
				b.handleMessage(sender, "bot-id", makeMessage("user-1", tc.command))
				if httpCalls.Load() != 0 {
					t.Errorf("self-lookup in compare made %d HTTP calls, want 0", httpCalls.Load())
				}
				wantSelf := "You can see your own stats at https://www.101weiqi.com/guan/"
				wantGuidance := "Please try again with two valid 101weiqi usernames"
				if len(sender.messages) != 2 || sender.messages[0] != wantSelf || sender.messages[1] != wantGuidance {
					t.Errorf("messages = %v, want [%q, %q]", sender.messages, wantSelf, wantGuidance)
				}
			})
		}
	})

	t.Run("missing first user sends invalid-username guidance and skips second user", func(t *testing.T) {
		var aliceHits, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/alice/":
				aliceHits.Add(1)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
			}
			http.NotFound(w, r)
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare ghost alice"))
		if aliceHits.Load() != 0 || leaderboardHits.Load() != 0 {
			t.Errorf("unexpected HTTP calls after invalid first user: alice=%d leaderboards=%d", aliceHits.Load(), leaderboardHits.Load())
		}
		wantNotFound := `101weiqi profile for the user "ghost" not found. Please check spelling/capitalization.`
		wantGuidance := "Please try again with two valid 101weiqi usernames"
		if len(sender.messages) != 2 || sender.messages[0] != wantNotFound || sender.messages[1] != wantGuidance {
			t.Errorf("messages = %v, want [%q, %q]", sender.messages, wantNotFound, wantGuidance)
		}
	})

	t.Run("missing second user aborts before fetching leaderboards", func(t *testing.T) {
		var leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				leaderboardHits.Add(1)
			}
			http.NotFound(w, r)
		}), true)

		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice ghost"))
		if leaderboardHits.Load() != 0 {
			t.Errorf("should not fetch leaderboards after invalid user; got %d hits", leaderboardHits.Load())
		}
		joined := strings.Join(sender.messages, "\n")
		if !strings.Contains(joined, "two valid 101weiqi usernames") {
			t.Errorf("expected invalid-username guidance, got %v", sender.messages)
		}
	})

	t.Run("friend failure aborts without invalid-username guidance", func(t *testing.T) {
		tests := []struct {
			name    string
			command string
		}{
			{name: "first user friend fails", command: "!compare newuser alice"},
			{name: "second user friend fails", command: "!compare alice newuser"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var aliceHits, leaderboardHits atomic.Int32
				b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/u/newuser/":
						http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
						fmt.Fprint(w, `<span class="staruser" userid="999"></span><input name="csrfmiddlewaretoken" value="mid-1">`)
					case r.URL.Path == "/u/alice/":
						aliceHits.Add(1)
						http.NotFound(w, r)
					case r.URL.Path == "/attionuser/":
						http.Error(w, "upstream error", http.StatusInternalServerError)
					case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
						leaderboardHits.Add(1)
						fmt.Fprint(w, "")
					default:
						http.NotFound(w, r)
					}
				}), true)
				if tc.name == "second user friend fails" {
					if err := b.addToFriendCache("alice", "101"); err != nil {
						t.Fatalf("addToFriendCache: %v", err)
					}
				}

				sender := &fakeSender{}
				b.handleMessage(sender, "bot-id", makeMessage("user-1", tc.command))
				if aliceHits.Load() != 0 || leaderboardHits.Load() != 0 {
					t.Errorf("unexpected HTTP calls after friend failure: alice=%d leaderboards=%d", aliceHits.Load(), leaderboardHits.Load())
				}
				wantFriendErr := "Error adding newuser to friends list. Please try again later."
				if len(sender.messages) != 1 || sender.messages[0] != wantFriendErr {
					t.Errorf("messages = %v, want only [%q]", sender.messages, wantFriendErr)
				}
				if _, cached := b.getUserIDFromFriendCache("newuser"); cached {
					t.Errorf("newuser must not be cached when friending failed")
				}
			})
		}
	})

	t.Run("missing both profile ID and CSRF sends profile ID and invalid-username messages", func(t *testing.T) {
		var profileGets, friendPosts atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/u/noid/":
				profileGets.Add(1)
				fmt.Fprint(w, `<div>no userid and no csrf</div>`)
			case "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare noid alice"))
		if profileGets.Load() != 1 || friendPosts.Load() != 0 {
			t.Errorf("HTTP counts = (profile=%d, friend=%d), want (1, 0)", profileGets.Load(), friendPosts.Load())
		}
		wantID := `Could not read profile ID for "noid".`
		wantGuidance := "Please try again with two valid 101weiqi usernames"
		if len(sender.messages) != 2 || sender.messages[0] != wantID || sender.messages[1] != wantGuidance {
			t.Errorf("messages = %v, want [%q, %q]", sender.messages, wantID, wantGuidance)
		}
	})

	t.Run("missing CSRF only aborts with friend error and no invalid-username guidance", func(t *testing.T) {
		var profileGets, friendPosts, aliceHits, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/nocookie/":
				profileGets.Add(1)
				fmt.Fprint(w, `<span class="staruser" userid="303"></span>`)
			case r.URL.Path == "/u/alice/":
				aliceHits.Add(1)
				http.NotFound(w, r)
			case r.URL.Path == "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, "")
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare nocookie alice"))
		if profileGets.Load() != 1 || friendPosts.Load() != 0 || aliceHits.Load() != 0 || leaderboardHits.Load() != 0 {
			t.Errorf("HTTP counts = (profile=%d, friend=%d, alice=%d, leaderboards=%d), want (1, 0, 0, 0)",
				profileGets.Load(), friendPosts.Load(), aliceHits.Load(), leaderboardHits.Load())
		}
		wantFriendErr := "Error adding nocookie to friends list. Please try again later."
		if len(sender.messages) != 1 || sender.messages[0] != wantFriendErr {
			t.Errorf("messages = %v, want only [%q]", sender.messages, wantFriendErr)
		}
		if _, cached := b.getUserIDFromFriendCache("nocookie"); cached {
			t.Errorf("nocookie must not be cached when CSRF is absent")
		}
	})

	t.Run("bad flag prefix returns full two-user usage string", func(t *testing.T) {
		b := setupHandlerBot(t, http.NotFoundHandler(), true)

		sender := &fakeSender{}
		b.handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice bob fg"))
		if len(sender.messages) != 1 || sender.messages[0] != "Usage: !compare <101weiqi_username> <101weiqi_username> [-ftg]" {
			t.Errorf("unexpected usage message: %v", sender.messages)
		}
	})
}

func TestEnsureUserFriended(t *testing.T) {
	t.Run("returns true without HTTP call when user is cached", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender := &fakeSender{}
		wasCached, err := b.ensureUserFriended(context.Background(), makeMessage("user-1", "!profile alice"), sender, "alice")
		if err != nil || !wasCached {
			t.Fatalf("ensureUserFriended() = (%v, %v), want (true, nil)", wasCached, err)
		}
		if httpCalls.Load() != 0 || len(sender.messages) != 0 {
			t.Errorf("expected 0 HTTP calls and 0 messages; got calls=%d msgs=%v", httpCalls.Load(), sender.messages)
		}
	})

	t.Run("returns errInvalidProfile on self-lookup without HTTP call", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		sender := &fakeSender{}
		wasCached, err := b.ensureUserFriended(context.Background(), makeMessage("user-1", "!profile botaccount"), sender, "botaccount")
		if wasCached || !errors.Is(err, errInvalidProfile) {
			t.Fatalf("ensureUserFriended() = (%v, %v), want (false, errInvalidProfile)", wasCached, err)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("self-lookup made %d HTTP calls, want 0", httpCalls.Load())
		}
	})

	t.Run("missing both profile ID and CSRF returns profile ID error", func(t *testing.T) {
		var profileGets, friendPosts atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/u/noid/":
				profileGets.Add(1)
				fmt.Fprint(w, `<div>no userid and no csrf</div>`)
			case "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		wasCached, err := b.ensureUserFriended(context.Background(), makeMessage("user-1", "!profile noid"), sender, "noid")
		if wasCached || !errors.Is(err, errInvalidProfile) || !errors.Is(err, errProfileIDAbsent) {
			t.Fatalf("ensureUserFriended() = (%v, %v), want (false, err wrapping errInvalidProfile and errProfileIDAbsent)", wasCached, err)
		}
		if profileGets.Load() != 1 || friendPosts.Load() != 0 {
			t.Errorf("HTTP counts = (profile=%d, friend=%d), want (1, 0)", profileGets.Load(), friendPosts.Load())
		}
		wantMsg := `Could not read profile ID for "noid".`
		if len(sender.messages) != 1 || sender.messages[0] != wantMsg {
			t.Errorf("messages = %v, want [%q]", sender.messages, wantMsg)
		}
		if _, cached := b.getUserIDFromFriendCache("noid"); cached {
			t.Errorf("noid must not be cached when profile ID is absent")
		}
	})

	t.Run("missing CSRF only returns friend error without caching", func(t *testing.T) {
		tests := []struct {
			name   string
			cookie *http.Cookie
			body   string
		}{
			{
				name: "missing csrftoken cookie",
				body: `<span class="staruser" userid="303"></span><input name="csrfmiddlewaretoken" value="mid-3">`,
			},
			{
				name:   "missing csrfmiddlewaretoken input",
				cookie: &http.Cookie{Name: "csrftoken", Value: "csrf-3", Path: "/"},
				body:   `<span class="staruser" userid="303"></span>`,
			},
			{
				name:   "csrfmiddlewaretoken input without value attribute",
				cookie: &http.Cookie{Name: "csrftoken", Value: "csrf-3", Path: "/"},
				body:   `<span class="staruser" userid="303"></span><input name="csrfmiddlewaretoken">`,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var profileGets, friendPosts atomic.Int32
				b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/u/nocsrf/":
						profileGets.Add(1)
						if tc.cookie != nil {
							http.SetCookie(w, tc.cookie)
						}
						fmt.Fprint(w, tc.body)
					case "/attionuser/":
						friendPosts.Add(1)
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}), true)

				sender := &fakeSender{}
				wasCached, err := b.ensureUserFriended(context.Background(), makeMessage("user-1", "!profile nocsrf"), sender, "nocsrf")
				if wasCached || err == nil || errors.Is(err, errInvalidProfile) || errors.Is(err, errProfileIDAbsent) {
					t.Fatalf("ensureUserFriended() = (%v, %v), want (false, friend error)", wasCached, err)
				}
				if profileGets.Load() != 1 || friendPosts.Load() != 0 {
					t.Errorf("HTTP counts = (profile=%d, friend=%d), want (1, 0)", profileGets.Load(), friendPosts.Load())
				}
				wantMsg := "Error adding nocsrf to friends list. Please try again later."
				if len(sender.messages) != 1 || sender.messages[0] != wantMsg {
					t.Errorf("messages = %v, want only [%q]", sender.messages, wantMsg)
				}
				if _, cached := b.getUserIDFromFriendCache("nocsrf"); cached {
					t.Errorf("nocsrf must not be cached when CSRF is missing")
				}
			})
		}
	})

	t.Run("returns non-validation error when friend POST fails", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/u/newuser/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="999"></span><input name="csrfmiddlewaretoken" value="mid-1">`)
			case "/attionuser/":
				http.Error(w, "upstream error", http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}), true)

		sender := &fakeSender{}
		wasCached, err := b.ensureUserFriended(context.Background(), makeMessage("user-1", "!profile newuser"), sender, "newuser")
		if wasCached || err == nil || errors.Is(err, errInvalidProfile) {
			t.Fatalf("ensureUserFriended() = (%v, %v), want (false, non-errInvalidProfile error)", wasCached, err)
		}
	})
}
