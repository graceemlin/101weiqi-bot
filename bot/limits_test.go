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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bwmarrin/discordgo"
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

		resp1 := &fakeInteractionResponder{}
		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			b.handleInteraction(context.Background(), resp1, makeSlashInteraction("user-1", "profile",
				strOpt("username", "alice"), boolOpt("refresh", true), boolOpt("truncate", true)))
		}()

		<-started
		resp2 := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), resp2, makeSlashInteraction("user-2", "profile",
			strOpt("username", "alice"), boolOpt("refresh", true), boolOpt("truncate", true)))
		close(release)
		<-done1

		if len(resp2.responses) != 1 || resp2.responses[0].Data.Flags != discordgo.MessageFlagsEphemeral ||
			len(resp2.edits) != 0 || !strings.Contains(resp2.lastContent(), "Bot is busy") {
			t.Errorf("second caller response = %+v, want ephemeral busy message", resp2.responses)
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

		r1 := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), r1, makeSlashInteraction("user-1", "profile",
			strOpt("username", "alice"), boolOpt("truncate", true)))
		if len(r1.edits) != 1 || !strings.Contains(r1.lastContent(), "Skill Test Results: alice") {
			t.Fatalf("first command failed: %+v", r1.edits)
		}

		// Same user within cooldown is blocked ephemerally before deferring.
		r2 := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), r2, makeSlashInteraction("user-1", "profile",
			strOpt("username", "alice"), boolOpt("truncate", true)))
		if len(r2.responses) != 1 || r2.responses[0].Data.Flags != discordgo.MessageFlagsEphemeral ||
			len(r2.edits) != 0 || !strings.Contains(r2.lastContent(), "Please wait") {
			t.Errorf("rapid repeat = %+v, want ephemeral cooldown reply", r2.responses)
		}

		// Different user succeeds immediately.
		r3 := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), r3, makeSlashInteraction("user-2", "profile",
			strOpt("username", "alice"), boolOpt("truncate", true)))
		if len(r3.edits) != 1 || !strings.Contains(r3.lastContent(), "Skill Test Results: alice") {
			t.Errorf("other user failed: %+v", r3.edits)
		}

		// Same user succeeds after cooldown elapses.
		nowMu.Lock()
		now = now.Add(3 * time.Second)
		nowMu.Unlock()
		r4 := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), r4, makeSlashInteraction("user-1", "profile",
			strOpt("username", "alice"), boolOpt("truncate", true)))
		if len(r4.edits) != 1 || !strings.Contains(r4.lastContent(), "Skill Test Results: alice") {
			t.Errorf("post-cooldown command failed: %+v", r4.edits)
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
		r := &fakeInteractionResponder{}
		b.handleInteraction(context.Background(), r, makeSlashInteraction("user-1", "profile",
			strOpt("username", u), boolOpt("truncate", true)))
		if !strings.Contains(r.lastContent(), "Skill Test Results: "+u) {
			t.Fatalf("expected %s to succeed, got %q", u, r.lastContent())
		}
	}

	// Third new user within the hour hits the cap.
	r3 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), r3, makeSlashInteraction("user-1", "profile",
		strOpt("username", "u3"), boolOpt("truncate", true)))
	if len(r3.edits) != 1 || !strings.Contains(r3.lastContent(), "Hourly limit") {
		t.Errorf("third follow = %+v, want hourly limit message", r3.edits)
	}
	if friendPosts.Load() != 2 {
		t.Errorf("friend POST count = %d, want 2", friendPosts.Load())
	}

	// Advancing one hour resets the sliding window.
	nowMu.Lock()
	now = now.Add(time.Hour + time.Second)
	nowMu.Unlock()
	r4 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), r4, makeSlashInteraction("user-1", "profile",
		strOpt("username", "u3"), boolOpt("truncate", true)))
	if !strings.Contains(r4.lastContent(), "Skill Test Results: u3") {
		t.Errorf("post-window follow failed: %q", r4.lastContent())
	}
	if friendPosts.Load() != 3 {
		t.Errorf("friend POST count = %d, want 3", friendPosts.Load())
	}
}

func TestSingleFlight_LeaderboardsAndFriends(t *testing.T) {
	t.Run("coalesces concurrent refreshes and survives leader cancellation", func(t *testing.T) {
		cacheDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var onceStart sync.Once
			var hits atomic.Int32

			jar, _ := cookiejar.New(nil)
			u, _ := url.Parse("http://example.test/home/")
			jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "sess", Path: "/"}})

			b, err := New(Config{
				CacheDir:       cacheDir,
				HomeURL:        "http://example.test/home/",
				LeaderboardURL: "http://example.test/guan/pop/",
				HTTPClient: &http.Client{
					Jar: jar,
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						hits.Add(1)
						if req.URL.Path == "/guan/pop/1/" {
							onceStart.Do(func() {
								close(started)
								<-release
							})
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Status:     "200 OK",
							Body:       io.NopCloser(strings.NewReader(`"alice", a b c d e 10, g 20,`)),
							Header:     make(http.Header),
							Request:    req,
						}, nil
					}),
				},
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}

			leaderCtx, cancelLeader := context.WithCancel(context.Background())
			defer cancelLeader()

			leaderErrCh := make(chan error, 1)
			go func() {
				_, err := b.concurrentLeaderboardRetrieval(leaderCtx, false)
				leaderErrCh <- err
			}()

			<-started

			waiterDone := make(chan error, 1)
			go func() {
				boards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
				if err == nil && len(boards) != numSkillTestLevels {
					err = fmt.Errorf("got %d levels, want %d", len(boards), numSkillTestLevels)
				}
				waiterDone <- err
			}()

			synctest.Wait()
			cancelLeader()
			if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
				t.Errorf("leader err = %v, want context.Canceled", err)
			}

			close(release)
			if err := <-waiterDone; err != nil {
				t.Fatalf("waiter failed after leader cancel: %v", err)
			}
			if got := hits.Load(); got != numSkillTestLevels {
				t.Errorf("leaderboard HTTP hits = %d, want %d (coalesced)", got, numSkillTestLevels)
			}
		})
	})

	t.Run("forced refresh does not join cached partial flight", func(t *testing.T) {
		startedCached := make(chan struct{})
		releaseCached := make(chan struct{})
		var level1Hits, level2Hits atomic.Int32

		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/guan/pop/1/":
				if level1Hits.Add(1) == 1 {
					close(startedCached)
					<-releaseCached
				}
				fmt.Fprint(w, "fresh-1")
			case "/guan/pop/2/":
				level2Hits.Add(1)
				fmt.Fprint(w, "fresh-2")
			default:
				fmt.Fprint(w, "fresh-other")
			}
		}), true)

		// Pre-cache levels 2..22 so cached=true only fetches level 1.
		b.skillTestCacheMu.Lock()
		for lvl := 2; lvl <= numSkillTestLevels; lvl++ {
			b.skillTestCaches[lvl] = fmt.Sprintf("cached-%d", lvl)
		}
		b.skillTestCacheMu.Unlock()

		cachedDone := make(chan error, 1)
		go func() {
			_, err := b.concurrentLeaderboardRetrieval(context.Background(), true)
			cachedDone <- err
		}()

		<-startedCached

		// Forced refresh (cached=false) runs its own flight and fetches level 2 too.
		boards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
		if err != nil {
			t.Fatalf("forced refresh failed: %v", err)
		}
		if boards[2] != "fresh-2" {
			t.Errorf("forced refresh level 2 = %q, want fresh-2", boards[2])
		}
		if level2Hits.Load() != 1 {
			t.Errorf("level 2 hits = %d, want 1", level2Hits.Load())
		}

		close(releaseCached)
		if err := <-cachedDone; err != nil {
			t.Fatalf("cached partial retrieval failed: %v", err)
		}
		if level1Hits.Load() != 2 {
			t.Errorf("level 1 hits = %d, want 2 (separate flights for cached=true and cached=false)", level1Hits.Load())
		}
	})

	t.Run("coalesces concurrent friend adds for same username", func(t *testing.T) {
		cacheDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var onceStart sync.Once
			var profileGets, friendPosts atomic.Int32

			jar, _ := cookiejar.New(nil)
			u, _ := url.Parse("http://example.test/home/")
			jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "sess", Path: "/"}})

			b, err := New(Config{
				CacheDir:     cacheDir,
				HomeURL:      "http://example.test/home/",
				ProfileURL:   "http://example.test/u/",
				AttentionURL: "http://example.test/attionuser/",
				HTTPClient: &http.Client{
					Jar: jar,
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						switch req.URL.Path {
						case "/u/frank/":
							profileGets.Add(1)
							onceStart.Do(func() {
								close(started)
								<-release
							})
							hdr := make(http.Header)
							hdr.Add("Set-Cookie", "csrftoken=csrf-f; Path=/")
							return &http.Response{
								StatusCode: http.StatusOK,
								Status:     "200 OK",
								Body:       io.NopCloser(strings.NewReader(`<span class="staruser" userid="606"></span><input name="csrfmiddlewaretoken" value="mid-f">`)),
								Header:     hdr,
								Request:    req,
							}, nil
						case "/attionuser/":
							friendPosts.Add(1)
							return &http.Response{
								StatusCode: http.StatusOK,
								Status:     "200 OK",
								Body:       io.NopCloser(strings.NewReader("")),
								Header:     make(http.Header),
								Request:    req,
							}, nil
						default:
							return &http.Response{
								StatusCode: http.StatusNotFound,
								Status:     "404 Not Found",
								Body:       io.NopCloser(strings.NewReader("not found")),
								Header:     make(http.Header),
								Request:    req,
							}, nil
						}
					}),
				},
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}

			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				if _, err := b.ensureFriendCached(context.Background(), "frank"); err != nil {
					t.Errorf("caller 1 failed: %v", err)
				}
			}()
			<-started
			go func() {
				defer wg.Done()
				if _, err := b.ensureFriendCached(context.Background(), "frank"); err != nil {
					t.Errorf("caller 2 failed: %v", err)
				}
			}()
			synctest.Wait()
			close(release)
			wg.Wait()

			if profileGets.Load() != 1 || friendPosts.Load() != 1 {
				t.Errorf("counts = (profile=%d, post=%d), want (1, 1)", profileGets.Load(), friendPosts.Load())
			}
		})
	})

	t.Run("shutdown cancels active shared flight", func(t *testing.T) {
		cacheDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			b, err := New(Config{
				CacheDir:       cacheDir,
				LeaderboardURL: "http://example.test/guan/pop/",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}),
				},
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}

			shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
			b.handlerMu.Lock()
			b.runCtx = shutdownCtx
			b.handlerMu.Unlock()

			errCh := make(chan error, 1)
			go func() {
				_, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
				errCh <- err
			}()

			synctest.Wait()
			cancelShutdown()

			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled on shutdown", err)
			}
		})
	})
}
