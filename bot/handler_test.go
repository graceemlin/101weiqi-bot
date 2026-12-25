package bot

import (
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

	"github.com/bwmarrin/discordgo"
)

type fakeSender struct {
	mu       sync.Mutex
	messages []string
	files    []sentFile
}

type sentFile struct {
	channelID string
	name      string
	size      int
}

func (f *fakeSender) ChannelMessageSend(channelID, content string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, content)
	return &discordgo.Message{ChannelID: channelID, Content: content}, nil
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

func setupHandlerEnv(t *testing.T, handler http.Handler, loggedIn bool) *httptest.Server {
	t.Helper()

	origClient := client
	origHome := HomeURL
	origLogin := LoginURL
	origLoginWQ := LoginWQURL
	origProfile := ProfileURL
	origAttention := AttentionURL
	origLeaderboard := LeaderboardURL
	origUsername := Username
	origPassword := Password
	origHelp := HelpMessage
	origCacheDir := CacheDir
	origCacheFile := CacheFile
	origHistogram := HistogramFile
	origRetryDelay := leaderboardRetryDelay

	friendCacheMu.Lock()
	origFriends := cachedFriendsMap
	cachedFriendsMap = make(map[string]string)
	friendCacheMu.Unlock()

	skillTestCacheMu.Lock()
	origSkill := skillTestCaches
	skillTestCaches = make(map[int]string)
	skillTestCacheMu.Unlock()

	srv := httptest.NewServer(handler)

	t.Cleanup(func() {
		srv.Close()
		client = origClient
		HomeURL = origHome
		LoginURL = origLogin
		LoginWQURL = origLoginWQ
		ProfileURL = origProfile
		AttentionURL = origAttention
		LeaderboardURL = origLeaderboard
		Username = origUsername
		Password = origPassword
		HelpMessage = origHelp
		CacheDir = origCacheDir
		CacheFile = origCacheFile
		HistogramFile = origHistogram
		leaderboardRetryDelay = origRetryDelay

		friendCacheMu.Lock()
		cachedFriendsMap = origFriends
		friendCacheMu.Unlock()

		skillTestCacheMu.Lock()
		skillTestCaches = origSkill
		skillTestCacheMu.Unlock()
	})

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
	client = &http.Client{Jar: jar}
	HomeURL = srv.URL + "/home/"
	LoginURL = srv.URL + "/login/"
	LoginWQURL = srv.URL + "/wq/login/"
	ProfileURL = srv.URL + "/u/"
	AttentionURL = srv.URL + "/attionuser/"
	LeaderboardURL = srv.URL + "/guan/pop/"
	Username = "botaccount"
	Password = "secret"
	HelpMessage = "test-help-text"
	CacheDir = filepath.Join(dir, "cache")
	CacheFile = filepath.Join(CacheDir, "friends.txt")
	HistogramFile = filepath.Join(CacheDir, "histogram.png")
	leaderboardRetryDelay = 0

	return srv
}

func seedCachedLeaderboards(t *testing.T, content string) {
	t.Helper()
	skillTestCacheMu.Lock()
	defer skillTestCacheMu.Unlock()
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		skillTestCaches[lvl] = content
	}
}

func TestHandleMessage_FilteringAndSessionGuards(t *testing.T) {
	var httpCalls atomic.Int32
	setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
	}), false)

	t.Run("ignores own messages", func(t *testing.T) {
		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("bot-id", "!help"))
		if len(sender.messages) != 0 || httpCalls.Load() != 0 {
			t.Errorf("expected no replies or HTTP calls for bot's own message; got msgs=%v calls=%d", sender.messages, httpCalls.Load())
		}
	})

	t.Run("ignores unrelated chat without triggering login", func(t *testing.T) {
		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "hello everyone"))
		if len(sender.messages) != 0 || httpCalls.Load() != 0 {
			t.Errorf("expected unrelated message to make 0 replies and 0 HTTP calls; got msgs=%v calls=%d", sender.messages, httpCalls.Load())
		}
	})

	t.Run("!help succeeds without 101weiqi session", func(t *testing.T) {
		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!help"))
		if len(sender.messages) != 1 || sender.messages[0] != "test-help-text" {
			t.Errorf("messages = %v, want [test-help-text]", sender.messages)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("!help should not hit 101weiqi; got %d HTTP calls", httpCalls.Load())
		}
	})

	t.Run("re-login failure replies cleanly instead of crashing", func(t *testing.T) {
		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "cookies aren't cookie-ing") {
			t.Errorf("expected cookie failure reply, got %v", sender.messages)
		}
	})
}

func TestHandleMessage_ProfileOrchestration(t *testing.T) {
	t.Run("disallows self-lookup without HTTP call", func(t *testing.T) {
		var httpCalls atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile botaccount"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "101weiqi.com/guan/") {
			t.Errorf("expected self-lookup warning, got %v", sender.messages)
		}
		if httpCalls.Load() != 0 {
			t.Errorf("self-lookup should not make HTTP calls, got %d", httpCalls.Load())
		}
	})

	t.Run("cached user with extra spaces uses cache without panic or HTTP calls", func(t *testing.T) {
		var httpCalls atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		if err := addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, `"alice", a b c d e 10, g 25,`)

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile   alice   "))
		if httpCalls.Load() != 0 {
			t.Errorf("cached profile lookup made %d HTTP calls, want 0", httpCalls.Load())
		}
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "Skill Test Results: alice") {
			t.Errorf("unexpected messages: %v", sender.messages)
		}
	})

	t.Run("-f refreshes leaderboards and -g uploads histogram", func(t *testing.T) {
		var leaderboardHits atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"alice", a b c d e 10, g 30,`)
				return
			}
			http.NotFound(w, r)
		}), true)

		if err := addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, "stale-cache")

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -fg"))
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("leaderboard hits = %d, want %d", leaderboardHits.Load(), numSkillTestLevels)
		}
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[0], "Fetching updated") || !strings.Contains(sender.messages[1], "10/10") {
			t.Errorf("unexpected messages: %v", sender.messages)
		}
		if len(sender.files) != 1 || sender.files[0].size == 0 {
			t.Errorf("expected 1 non-empty histogram file upload, got %+v", sender.files)
		}
	})

	t.Run("invalid and duplicate flags report both errors without HTTP calls", func(t *testing.T) {
		var httpCalls atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -ffx"))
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
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile newuser"))
		if len(sender.messages) != 1 || !strings.Contains(sender.messages[0], "Error adding newuser to friends list") {
			t.Errorf("expected friend failure reply, got %v", sender.messages)
		}
		if _, cached := getUserIDFromFriendCache("newuser"); cached {
			t.Errorf("newuser should NOT be cached when friending failed")
		}
	})

	t.Run("leaderboard failure replies gracefully without crashing", func(t *testing.T) {
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream down", http.StatusBadGateway)
		}), true)

		if err := addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!profile alice -f"))
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[1], "Error fetching skill test leaderboards") {
			t.Errorf("expected leaderboard error reply, got %v", sender.messages)
		}
	})
}

func TestHandleMessage_CompareOrchestration(t *testing.T) {
	t.Run("uncached second user is friended and refreshes leaderboards", func(t *testing.T) {
		var friendPostCount, leaderboardHits atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/bob/":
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

		if err := addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, "stale-without-bob")

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice bob -t"))
		if friendPostCount.Load() != 1 {
			t.Errorf("friend POST count = %d, want 1", friendPostCount.Load())
		}
		if leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("expected fresh leaderboard fetch when second user is uncached; got %d hits", leaderboardHits.Load())
		}
		if id, ok := getUserIDFromFriendCache("bob"); !ok || id != "202" {
			t.Errorf("bob cache entry = (%q, %v), want (202, true)", id, ok)
		}
		if len(sender.messages) != 2 || !strings.Contains(sender.messages[1], "+ Wins: 22") {
			t.Errorf("unexpected comparison reply: %v", sender.messages)
		}
	})

	t.Run("missing second user aborts before fetching leaderboards", func(t *testing.T) {
		var leaderboardHits atomic.Int32
		setupHandlerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				leaderboardHits.Add(1)
			}
			http.NotFound(w, r)
		}), true)

		if err := addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice ghost"))
		if leaderboardHits.Load() != 0 {
			t.Errorf("should not fetch leaderboards after invalid user; got %d hits", leaderboardHits.Load())
		}
		joined := strings.Join(sender.messages, "\n")
		if !strings.Contains(joined, "two valid 101weiqi usernames") {
			t.Errorf("expected invalid-username guidance, got %v", sender.messages)
		}
	})

	t.Run("bad flag prefix returns full two-user usage string", func(t *testing.T) {
		setupHandlerEnv(t, http.NotFoundHandler(), true)

		sender := &fakeSender{}
		handleMessage(sender, "bot-id", makeMessage("user-1", "!compare alice bob fg"))
		if len(sender.messages) != 1 || sender.messages[0] != "Usage: !compare <101weiqi_username> <101weiqi_username> <flag>" {
			t.Errorf("unexpected usage message: %v", sender.messages)
		}
	})
}
