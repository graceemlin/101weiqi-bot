package bot

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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

		if err := b.login(); err == nil || !strings.Contains(err.Error(), "sessionid") {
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

		if err := b.login(); err == nil || !strings.Contains(err.Error(), "429") {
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

		if err := b.login(); err != nil {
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
	if err := b.login(); err == nil {
		t.Fatal("expected failure 1")
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}

	// Blocked before 1m elapses.
	now = now.Add(30 * time.Second)
	if err := b.login(); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected cooldown error, got %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts during cooldown = %d, want 1", attempts.Load())
	}

	// Failure 2 at +1m -> 2m cooldown.
	now = now.Add(30 * time.Second)
	if err := b.login(); err == nil {
		t.Fatal("expected failure 2")
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	now = now.Add(90 * time.Second)
	if err := b.login(); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 2m cooldown error, got %v", err)
	}

	// Failure 3 at +2m -> 4m cooldown.
	now = now.Add(30 * time.Second)
	if err := b.login(); err == nil {
		t.Fatal("expected failure 3")
	}
	now = now.Add(3 * time.Minute)
	if err := b.login(); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 4m cooldown error, got %v", err)
	}

	// Failure 4 at +4m -> capped at 5m cooldown.
	now = now.Add(1 * time.Minute)
	if err := b.login(); err == nil {
		t.Fatal("expected failure 4")
	}
	now = now.Add(4 * time.Minute)
	if err := b.login(); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected 5m capped cooldown error, got %v", err)
	}

	// Succeeds at +5m and resets failure counter.
	now = now.Add(1 * time.Minute)
	allowSuccess.Store(true)
	if err := b.login(); err != nil {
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
