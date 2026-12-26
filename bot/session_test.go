package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLogin_StatusAndFreshSessionCookie(t *testing.T) {
	t.Run("rejects failed POST even when stale sessionid exists in jar", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
			case "/wq/login/":
				// Return 200 without Set-Cookie: sessionid.
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookiejar.New: %v", err)
		}
		u, _ := url.Parse(srv.URL + "/home/")
		jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "stale-session", Path: "/"}})

		b, err := New(Config{
			Username:   "bot",
			Password:   "pass",
			HomeURL:    srv.URL + "/home/",
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: &http.Client{Jar: jar},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "sessionid") {
			t.Fatalf("login() error = %v, want missing fresh sessionid error", err)
		}
	})

	t.Run("rejects non-2xx login POST status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
			case "/wq/login/":
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "should-ignore", Path: "/"})
				http.Error(w, "throttled", http.StatusTooManyRequests)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b, err := New(Config{
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("login() error = %v, want 429 status error", err)
		}
	})

	t.Run("accepts fresh sessionid from redirect chain", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
			case "/wq/login/":
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "fresh-redirect-sess", Path: "/"})
				http.Redirect(w, r, "/home/", http.StatusFound)
			case "/home/":
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		jar, _ := cookiejar.New(nil)
		b, err := New(Config{
			HomeURL:    srv.URL + "/home/",
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: &http.Client{Jar: jar},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		if err := b.login(context.Background()); err != nil {
			t.Fatalf("login() unexpected error: %v", err)
		}
	})
}

func TestLogin_ExponentialFailureCooldown(t *testing.T) {
	var attempts atomic.Int32
	var allowSuccess atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			attempts.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			if allowSuccess.Load() {
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "ok-sess", Path: "/"})
				w.WriteHeader(http.StatusOK)
				return
			}
			http.Error(w, "throttled", http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	b, err := New(Config{
		LoginURL:              srv.URL + "/login/",
		LoginWQURL:            srv.URL + "/wq/login/",
		LoginFailureBaseDelay: 1 * time.Minute,
		LoginFailureMaxDelay:  5 * time.Minute,
		HTTPClient:            srv.Client(),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	b.now = func() time.Time { return now }

	// Failure 1 -> 1m cooldown.
	if err := b.login(context.Background()); err == nil {
		t.Fatal("expected failure 1")
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}

	// Blocked before 1m elapses.
	now = now.Add(30 * time.Second)
	if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected cooldown error, got %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts during cooldown = %d, want 1", attempts.Load())
	}

	// Failure 2 at +1m -> 2m cooldown.
	now = now.Add(30 * time.Second)
	if err := b.login(context.Background()); err == nil {
		t.Fatal("expected failure 2")
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	now = now.Add(90 * time.Second)
	if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 2m cooldown error, got %v", err)
	}

	// Failure 3 at +2m -> 4m cooldown.
	now = now.Add(30 * time.Second)
	if err := b.login(context.Background()); err == nil {
		t.Fatal("expected failure 3")
	}
	now = now.Add(3 * time.Minute)
	if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 4m cooldown error, got %v", err)
	}

	// Failure 4 at +4m -> capped at 5m cooldown.
	now = now.Add(1 * time.Minute)
	if err := b.login(context.Background()); err == nil {
		t.Fatal("expected failure 4")
	}
	now = now.Add(4 * time.Minute)
	if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 5m capped cooldown error, got %v", err)
	}

	// Succeeds at +5m and resets failure counter.
	now = now.Add(1 * time.Minute)
	allowSuccess.Store(true)
	if err := b.login(context.Background()); err != nil {
		t.Fatalf("expected recovery login to succeed, got %v", err)
	}
	if b.loginFailures != 0 || !b.loginBlockedUntil.IsZero() {
		t.Errorf("cooldown state not cleared: failures=%d until=%v", b.loginFailures, b.loginBlockedUntil)
	}
}

func TestInit_AllowDeferredLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	cacheFile := filepath.Join(cacheDir, "friends.txt")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(cacheFile, []byte("alice:101\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	t.Run("default fails Init on login error", func(t *testing.T) {
		b, err := New(Config{
			CacheDir:   cacheDir,
			CacheFile:  cacheFile,
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Init(); err == nil {
			t.Fatal("expected Init() error when AllowDeferredLogin is false")
		}
	})

	t.Run("AllowDeferredLogin loads caches when initial login fails", func(t *testing.T) {
		b, err := New(Config{
			CacheDir:           cacheDir,
			CacheFile:          cacheFile,
			LoginURL:           srv.URL + "/login/",
			LoginWQURL:         srv.URL + "/wq/login/",
			AllowDeferredLogin: true,
			HTTPClient:         srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Init(); err != nil {
			t.Fatalf("Init() with AllowDeferredLogin failed: %v", err)
		}
		if id, ok := b.getUserIDFromFriendCache("alice"); !ok || id != "101" {
			t.Errorf("alice cache = (%q, %v), want (101, true)", id, ok)
		}
	})
}

func TestSessionRecovery_ConcurrentLeaderboardsDeduplicateRelogin(t *testing.T) {
	var loginPosts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-new", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-new">`)
		case r.URL.Path == "/wq/login/":
			loginPosts.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "fresh-session", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
			c, err := r.Cookie("sessionid")
			if err != nil || c.Value != "fresh-session" {
				http.Redirect(w, r, "/login/", http.StatusFound)
				return
			}
			fmt.Fprintf(w, `"alice", a b c d e 10, g 20,`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(srv.URL + "/home/")
	jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "revoked-session", Path: "/"}})

	b, err := New(Config{
		CacheDir:       t.TempDir(),
		HomeURL:        srv.URL + "/home/",
		LoginURL:       srv.URL + "/login/",
		LoginWQURL:     srv.URL + "/wq/login/",
		LeaderboardURL: srv.URL + "/guan/pop/",
		HTTPClient:     &http.Client{Jar: jar},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	b.sleep = func(time.Duration) {}

	boards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
	if err != nil {
		t.Fatalf("concurrentLeaderboardRetrieval() failed: %v", err)
	}
	if len(boards) != numSkillTestLevels {
		t.Fatalf("got %d levels, want %d", len(boards), numSkillTestLevels)
	}
	if got := loginPosts.Load(); got != 1 {
		t.Errorf("login POSTs = %d, want 1", got)
	}
}

func TestSessionRecovery_FriendAndProfileRetryOnce(t *testing.T) {
	t.Run("recovers from revoked session during ensureUserFriended", func(t *testing.T) {
		var loginPosts, friendPosts atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-2", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-2">`)
			case "/wq/login/":
				loginPosts.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "fresh-session", Path: "/"})
				w.WriteHeader(http.StatusOK)
			case "/u/alice/":
				c, err := r.Cookie("sessionid")
				if err != nil || c.Value != "fresh-session" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-alice", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="101"></span><input name="csrfmiddlewaretoken" value="mid-alice">`)
			case "/attionuser/":
				friendPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}), true)

		wasCached, err := b.ensureFriendCached(context.Background(), "alice")
		if err != nil || wasCached {
			t.Fatalf("ensureUserFriended() = (%v, %v), want (false, nil)", wasCached, err)
		}
		if loginPosts.Load() != 1 || friendPosts.Load() != 1 {
			t.Errorf("counts = (login=%d, friend=%d), want (1, 1)", loginPosts.Load(), friendPosts.Load())
		}
	})

	t.Run("recovers from 403 in addFriendRemote under concurrent readers", func(t *testing.T) {
		var loginPosts atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-2", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-2">`)
			case "/wq/login/":
				loginPosts.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "fresh-session", Path: "/"})
				w.WriteHeader(http.StatusOK)
			case "/u/alice/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-a", Path: "/"})
				fmt.Fprint(w, `<span class="staruser" userid="101"></span><input name="csrfmiddlewaretoken" value="mid-a">`)
			case "/attionuser/":
				c, err := r.Cookie("sessionid")
				if err != nil || c.Value != "fresh-session" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}), true)

		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := b.addFriendRemote(context.Background(), "alice"); err != nil {
					t.Errorf("addFriendRemote() failed: %v", err)
				}
			}()
		}
		wg.Wait()

		if loginPosts.Load() != 1 {
			t.Errorf("login POSTs = %d, want 1", loginPosts.Load())
		}
	})

	t.Run("stops after single retry when server keeps returning 401", func(t *testing.T) {
		var popHits, loginPosts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-2", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-2">`)
			case r.URL.Path == "/wq/login/":
				loginPosts.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "fresh-session", Path: "/"})
				w.WriteHeader(http.StatusOK)
			case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
				popHits.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		jar, _ := cookiejar.New(nil)
		u, _ := url.Parse(srv.URL + "/home/")
		jar.SetCookies(u, []*http.Cookie{{Name: "sessionid", Value: "old", Path: "/"}})

		b, err := New(Config{
			CacheDir:       t.TempDir(),
			HomeURL:        srv.URL + "/home/",
			LoginURL:       srv.URL + "/login/",
			LoginWQURL:     srv.URL + "/wq/login/",
			LeaderboardURL: srv.URL + "/guan/pop/",
			HTTPClient:     &http.Client{Jar: jar},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		_, err = b.fetchLeaderboard(false, 1)
		if !errors.Is(err, errSessionExpired) {
			t.Fatalf("fetchLeaderboard() error = %v, want errSessionExpired", err)
		}
		if loginPosts.Load() != 1 || popHits.Load() != 2 {
			t.Errorf("counts = (login=%d, pop=%d), want (1, 2)", loginPosts.Load(), popHits.Load())
		}
	})

	t.Run("retries 503 login-page response without a new login", func(t *testing.T) {
		var popHits, loginGets, loginPosts, sleeps atomic.Int32
		b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/guan/pop/1/":
				if popHits.Add(1) == 1 {
					http.Redirect(w, r, "/login/", http.StatusFound)
					return
				}
				fmt.Fprint(w, "board-data")
			case "/login/":
				loginGets.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `<form action="/wq/login/"><input name="csrfmiddlewaretoken" value="mid"></form>`)
			case "/wq/login/":
				loginPosts.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}), true)
		b.sleep = func(time.Duration) { sleeps.Add(1) }

		got, err := b.fetchLeaderboard(false, 1)
		if err != nil {
			t.Fatalf("fetchLeaderboard() unexpected error: %v", err)
		}
		if got != "board-data" {
			t.Errorf("fetchLeaderboard() = %q, want board-data", got)
		}
		if popHits.Load() != 2 || loginGets.Load() != 1 || loginPosts.Load() != 0 || sleeps.Load() != 1 {
			t.Errorf("counts = (pop=%d, loginGet=%d, loginPost=%d, sleep=%d), want (2, 1, 0, 1)",
				popHits.Load(), loginGets.Load(), loginPosts.Load(), sleeps.Load())
		}
	})
}

func TestLogin_ErrorPathsAndFormPayload(t *testing.T) {
	t.Run("rejects nil HTTP client", func(t *testing.T) {
		b := &Bot{cfg: DefaultConfig()}
		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP client") {
			t.Fatalf("login() error = %v, want HTTP client error", err)
		}
	})

	t.Run("rejects non-200 login page status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		b, err := New(Config{LoginURL: srv.URL + "/login/", LoginWQURL: srv.URL + "/wq/login/", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("login() error = %v, want 503 status error", err)
		}
	})

	t.Run("rejects missing csrftoken cookie", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		}))
		defer srv.Close()

		b, err := New(Config{LoginURL: srv.URL + "/login/", LoginWQURL: srv.URL + "/wq/login/", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "csrftoken") {
			t.Fatalf("login() error = %v, want csrftoken error", err)
		}
	})

	t.Run("rejects missing csrfmiddlewaretoken input", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<form></form>`)
		}))
		defer srv.Close()

		b, err := New(Config{LoginURL: srv.URL + "/login/", LoginWQURL: srv.URL + "/wq/login/", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.login(context.Background()); err == nil || !strings.Contains(err.Error(), "csrfmiddlewaretoken") {
			t.Fatalf("login() error = %v, want csrfmiddlewaretoken error", err)
		}
	})

	t.Run("sends expected form fields and derived Origin and Referer headers", func(t *testing.T) {
		var gotForm url.Values
		var gotOrigin, gotReferer, gotXRW string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-val", Path: "/"})
				fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-val">`)
			case "/wq/login/":
				if err := r.ParseForm(); err == nil {
					gotForm = r.PostForm
				}
				gotOrigin = r.Header.Get("Origin")
				gotReferer = r.Header.Get("Referer")
				gotXRW = r.Header.Get("X-Requested-With")
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "ok-session", Path: "/"})
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b, err := New(Config{
			Username:   "testuser",
			Password:   "testpass",
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.login(context.Background()); err != nil {
			t.Fatalf("login(): %v", err)
		}
		if gotForm.Get("username") != "testuser" || gotForm.Get("password") != "testpass" || gotForm.Get("csrfmiddlewaretoken") != "mid-val" {
			t.Errorf("unexpected login form: %v", gotForm)
		}
		if gotOrigin != srv.URL || gotReferer != srv.URL+"/login/" || gotXRW != "XMLHttpRequest" {
			t.Errorf("headers = (Origin=%q, Referer=%q, XRW=%q), want (%q, %q, XMLHttpRequest)",
				gotOrigin, gotReferer, gotXRW, srv.URL, srv.URL+"/login/")
		}
	})
}
