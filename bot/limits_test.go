package bot

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimits_CommandSemaphoreAndCooldown(t *testing.T) {
	t.Run("semaphore rejects excess concurrent commands", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var onceStart sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				onceStart.Do(func() {
					close(started)
					<-release
				})
				fmt.Fprint(w, `"alice", a b c d e 10, g 20,`)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		jar, _ := cookiejar.New(nil)
		u, _ := url.Parse(srv.URL + "/home/")
		jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "sess", Path: "/"}})

		b, err := New(Config{
			CacheDir:              t.TempDir(),
			HomeURL:               srv.URL + "/home/",
			LeaderboardURL:        srv.URL + "/guan/pop/",
			MaxConcurrentCommands: 1,
			HTTPClient:            &http.Client{Jar: jar},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}

		sender1 := &fakeSender{}
		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			b.handleMessage(sender1, "bot-id", makeMessage("user-1", "!profile alice -ft"))
		}()

		<-started
		sender2 := &fakeSender{}
		b.handleMessage(sender2, "bot-id", makeMessage("user-2", "!profile alice -ft"))
		close(release)
		<-done1

		if len(sender2.messages) != 1 || !strings.Contains(sender2.messages[0], "Bot is busy") {
			t.Errorf("second caller messages = %v, want busy message", sender2.messages)
		}
	})

	t.Run("per-user cooldown blocks rapid repeats and allows other users", func(t *testing.T) {
		var nowMu sync.Mutex
		now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

		b := setupHandlerBot(t, http.NotFoundHandler(), true)
		b.cfg.CommandCooldown = 3 * time.Second
		b.now = func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}
		if err := b.addToFriendCache("alice", "101"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		seedCachedLeaderboards(t, b, `"alice", a b c d e 10, g 20,`)

		s1 := &fakeSender{}
		b.handleMessage(s1, "bot-id", makeMessage("user-1", "!profile alice -t"))
		if len(s1.messages) != 1 || !strings.Contains(s1.messages[0], "Skill Test Results: alice") {
			t.Fatalf("first command failed: %v", s1.messages)
		}

		// Same user within cooldown is blocked.
		s2 := &fakeSender{}
		b.handleMessage(s2, "bot-id", makeMessage("user-1", "!profile alice -t"))
		if len(s2.messages) != 1 || !strings.Contains(s2.messages[0], "Please wait") {
			t.Errorf("rapid repeat = %v, want cooldown reply", s2.messages)
		}

		// Different user succeeds immediately.
		s3 := &fakeSender{}
		b.handleMessage(s3, "bot-id", makeMessage("user-2", "!profile alice -t"))
		if len(s3.messages) != 1 || !strings.Contains(s3.messages[0], "Skill Test Results: alice") {
			t.Errorf("other user failed: %v", s3.messages)
		}

		// Same user succeeds after cooldown elapses.
		nowMu.Lock()
		now = now.Add(3 * time.Second)
		nowMu.Unlock()
		s4 := &fakeSender{}
		b.handleMessage(s4, "bot-id", makeMessage("user-1", "!profile alice -t"))
		if len(s4.messages) != 1 || !strings.Contains(s4.messages[0], "Skill Test Results: alice") {
			t.Errorf("post-cooldown command failed: %v", s4.messages)
		}
	})
}

func TestLimits_GlobalHourlyFollowCap(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var friendPosts atomic.Int32

	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/u/"):
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<span class="staruser" userid="101"></span><input name="csrfmiddlewaretoken" value="mid-1">`)
		case r.URL.Path == "/attionuser/":
			friendPosts.Add(1)
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
			fmt.Fprint(w, `"u1", a b c d e 10, g 20, "u2", a b c d e 9, g 25, "u3", a b c d e 8, g 30,`)
		default:
			http.NotFound(w, r)
		}
	}), true)
	b.cfg.MaxFollowsPerHour = 2
	b.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	// First two new users succeed.
	for _, u := range []string{"u1", "u2"} {
		s := &fakeSender{}
		b.handleMessage(s, "bot-id", makeMessage("user-1", "!profile "+u+" -t"))
		if !strings.Contains(strings.Join(s.messages, "\n"), "Skill Test Results: "+u) {
			t.Fatalf("expected %s to succeed, got %v", u, s.messages)
		}
	}

	// Third new user within the hour hits the cap.
	s3 := &fakeSender{}
	b.handleMessage(s3, "bot-id", makeMessage("user-1", "!profile u3 -t"))
	if len(s3.messages) != 1 || !strings.Contains(s3.messages[0], "Hourly limit") {
		t.Errorf("third follow = %v, want hourly limit message", s3.messages)
	}
	if friendPosts.Load() != 2 {
		t.Errorf("friend POST count = %d, want 2", friendPosts.Load())
	}

	// Advancing one hour resets the sliding window.
	nowMu.Lock()
	now = now.Add(time.Hour + time.Second)
	nowMu.Unlock()
	s4 := &fakeSender{}
	b.handleMessage(s4, "bot-id", makeMessage("user-1", "!profile u3 -t"))
	if !strings.Contains(strings.Join(s4.messages, "\n"), "Skill Test Results: u3") {
		t.Errorf("post-window follow failed: %v", s4.messages)
	}
	if friendPosts.Load() != 3 {
		t.Errorf("friend POST count = %d, want 3", friendPosts.Load())
	}
}
