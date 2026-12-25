package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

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

func TestHandleInteraction_UncachedAndErrorPaths(t *testing.T) {
	t.Run("uncached user validates, friends, caches, and refreshes leaderboards", func(t *testing.T) {
		var profileGets, friendPosts, leaderboardHits atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/u/bob/":
				profileGets.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-bob", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="202"></span><input name="csrfmiddlewaretoken" value="mid-bob">`)
			case r.URL.Path == "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				leaderboardHits.Add(1)
				fmt.Fprint(w, `"bob", a b c d e 10, g 25,`)
			default:
				http.NotFound(w, r)
			}
		}), true)
		seedCachedLeaderboards(t, b, "stale-without-bob")

		resp := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile", strOpt("username", "bob"), boolOpt("truncate", true)))
		if profileGets.Load() != 1 || friendPosts.Load() != 1 || leaderboardHits.Load() != numSkillTestLevels {
			t.Errorf("counts = (profile=%d, post=%d, boards=%d), want (1, 1, %d)",
				profileGets.Load(), friendPosts.Load(), leaderboardHits.Load(), numSkillTestLevels)
		}
		if id, ok := b.getUserIDFromFriendCache("bob"); !ok || id != "202" {
			t.Errorf("bob cache = (%q, %v), want (202, true)", id, ok)
		}
		if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, "Skill Test Results: bob") {
			t.Errorf("unexpected edits: %+v", resp.edits)
		}
	})

	t.Run("missing profile and friend failure edit cleanly without polluting cache", func(t *testing.T) {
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

		respGhost := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), respGhost, makeSlashInteraction("user-1", "profile", strOpt("username", "ghost")))
		if len(respGhost.edits) != 1 || !strings.Contains(respGhost.edits[0].content, `"ghost" not found`) {
			t.Errorf("ghost edit = %+v", respGhost.edits)
		}
		if _, cached := b.getUserIDFromFriendCache("ghost"); cached {
			t.Error("ghost must not be cached")
		}

		respFail := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), respFail, makeSlashInteraction("user-1", "profile", strOpt("username", "newuser")))
		if len(respFail.edits) != 1 || !strings.Contains(respFail.edits[0].content, "Error adding newuser to friends list") {
			t.Errorf("friend fail edit = %+v", respFail.edits)
		}
		if _, cached := b.getUserIDFromFriendCache("newuser"); cached {
			t.Error("newuser must not be cached on friend failure")
		}
	})

	t.Run("compare disallows self-lookup and handles missing first user", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
			http.NotFound(w, r)
		}), true)

		for _, pair := range [][2]string{{"botaccount", "alice"}, {"alice", "botaccount"}} {
			resp := &fakeInteractionResponder{}
			b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "compare", strOpt("user1", pair[0]), strOpt("user2", pair[1])))
			if len(resp.responses) != 1 || resp.responses[0].Data.Flags != discordgo.MessageFlagsEphemeral || len(resp.edits) != 0 {
				t.Errorf("pair %v: expected ephemeral response only", pair)
			}
		}
		if httpCalls.Load() != 0 {
			t.Errorf("self-lookup HTTP calls = %d, want 0", httpCalls.Load())
		}

		respMissing := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), respMissing, makeSlashInteraction("user-1", "compare", strOpt("user1", "ghost"), strOpt("user2", "alice")))
		if len(respMissing.edits) != 1 || !strings.Contains(respMissing.edits[0].content, "two valid 101weiqi usernames") {
			t.Errorf("unexpected missing user edit: %+v", respMissing.edits)
		}
	})
}

func TestEnsureFriendCached(t *testing.T) {
	t.Run("returns true without HTTP call when user is cached", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		wasCached, err := b.ensureFriendCached(context.Background(), "alice")
		if err != nil || !wasCached || httpCalls.Load() != 0 {
			t.Fatalf("ensureFriendCached() = (%v, %v) calls=%d, want (true, nil) calls=0", wasCached, err, httpCalls.Load())
		}
	})

	t.Run("returns errInvalidProfile on self-lookup without HTTP call", func(t *testing.T) {
		var httpCalls atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}), true)

		wasCached, err := b.ensureFriendCached(context.Background(), "botaccount")
		if wasCached || !errors.Is(err, errInvalidProfile) || httpCalls.Load() != 0 {
			t.Fatalf("ensureFriendCached() = (%v, %v) calls=%d, want (false, errInvalidProfile) calls=0", wasCached, err, httpCalls.Load())
		}
	})

	t.Run("missing profile ID returns errProfileIDAbsent", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<div>no userid</div>`)
		}), true)

		wasCached, err := b.ensureFriendCached(context.Background(), "noid")
		if wasCached || !errors.Is(err, errInvalidProfile) || !errors.Is(err, errProfileIDAbsent) {
			t.Fatalf("ensureFriendCached() = (%v, %v), want errProfileIDAbsent", wasCached, err)
		}
	})

	t.Run("missing CSRF returns friend error without caching", func(t *testing.T) {
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<span class="staruser" userid="303"></span>`)
		}), true)

		wasCached, err := b.ensureFriendCached(context.Background(), "nocsrf")
		if wasCached || err == nil || errors.Is(err, errInvalidProfile) {
			t.Fatalf("ensureFriendCached() = (%v, %v), want friend error", wasCached, err)
		}
		if _, cached := b.getUserIDFromFriendCache("nocsrf"); cached {
			t.Error("nocsrf must not be cached")
		}
	})
}
