package bot

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type trackingBody struct {
	reader io.Reader
	closed atomic.Bool
	onDone func()
}

func (tb *trackingBody) Read(p []byte) (int, error) {
	return tb.reader.Read(p)
}

func (tb *trackingBody) Close() error {
	if tb.closed.CompareAndSwap(false, true) && tb.onDone != nil {
		tb.onDone()
	}
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func resetLeaderboardTestState(t *testing.T) {
	t.Helper()
	origClient := client
	origLeaderboardURL := LeaderboardURL
	origCacheDir := CacheDir
	origRetryDelay := leaderboardRetryDelay

	skillTestCacheMu.Lock()
	origCaches := skillTestCaches
	skillTestCaches = make(map[int]string)
	skillTestCacheMu.Unlock()

	t.Cleanup(func() {
		client = origClient
		LeaderboardURL = origLeaderboardURL
		CacheDir = origCacheDir
		leaderboardRetryDelay = origRetryDelay

		skillTestCacheMu.Lock()
		skillTestCaches = origCaches
		skillTestCacheMu.Unlock()
	})

	CacheDir = t.TempDir()
	leaderboardRetryDelay = 0
}

func TestFetchLeaderboard_ClosesRetryResponseBodies(t *testing.T) {
	t.Run("succeeds after retries and closes all intermediate bodies", func(t *testing.T) {
		resetLeaderboardTestState(t)

		var opened, closed atomic.Int32
		var attempts atomic.Int32

		client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempt := attempts.Add(1)
				opened.Add(1)
				status := http.StatusTooManyRequests
				bodyText := "rate limited"
				if attempt == 4 {
					status = http.StatusOK
					bodyText = "leaderboard-level-3-data"
				}
				return &http.Response{
					StatusCode: status,
					Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
					Body: &trackingBody{
						reader: strings.NewReader(bodyText),
						onDone: func() { closed.Add(1) },
					},
					Header: make(http.Header),
				}, nil
			}),
		}
		LeaderboardURL = "http://example.test/guan/pop/"

		got, err := fetchLeaderboard(false, 3)
		if err != nil {
			t.Fatalf("fetchLeaderboard returned unexpected error: %v", err)
		}
		if got != "leaderboard-level-3-data" {
			t.Errorf("got %q, want %q", got, "leaderboard-level-3-data")
		}
		if opened.Load() != 4 {
			t.Errorf("opened = %d, want 4", opened.Load())
		}
		if closed.Load() != opened.Load() {
			t.Errorf("leaked response bodies: closed=%d, opened=%d", closed.Load(), opened.Load())
		}
	})

	t.Run("exhausted retries closes every response body and returns error", func(t *testing.T) {
		resetLeaderboardTestState(t)

		var opened, closed atomic.Int32

		client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				opened.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Status:     "503 Service Unavailable",
					Body: &trackingBody{
						reader: strings.NewReader("unavailable"),
						onDone: func() { closed.Add(1) },
					},
					Header: make(http.Header),
				}, nil
			}),
		}
		LeaderboardURL = "http://example.test/guan/pop/"

		_, err := fetchLeaderboard(false, 7)
		if err == nil {
			t.Fatalf("expected error after exhausted retries, got nil")
		}
		if !strings.Contains(err.Error(), "503") {
			t.Errorf("error %q should mention 503 status", err.Error())
		}
		wantAttempts := int32(1 + maxLeaderboardRetries)
		if opened.Load() != wantAttempts {
			t.Errorf("opened = %d, want %d", opened.Load(), wantAttempts)
		}
		if closed.Load() != opened.Load() {
			t.Errorf("leaked response bodies: closed=%d, opened=%d", closed.Load(), opened.Load())
		}
	})

	t.Run("redirect error with non-nil response still closes body", func(t *testing.T) {
		resetLeaderboardTestState(t)

		var opened, closed atomic.Int32
		redirectErr := errors.New("simulated redirect policy failure")

		client = &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return redirectErr
			},
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				opened.Add(1)
				header := make(http.Header)
				header.Set("Location", "http://example.test/other")
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Request:    req,
					Body: &trackingBody{
						reader: strings.NewReader("redirect"),
						onDone: func() { closed.Add(1) },
					},
					Header: header,
				}, nil
			}),
		}
		LeaderboardURL = "http://example.test/guan/pop/"

		_, err := fetchLeaderboard(false, 2)
		if err == nil {
			t.Fatalf("expected error from redirect failure, got nil")
		}
		if closed.Load() != opened.Load() {
			t.Errorf("leaked response bodies on redirect error: closed=%d, opened=%d", closed.Load(), opened.Load())
		}
	})

	t.Run("returns cached leaderboard without HTTP request", func(t *testing.T) {
		resetLeaderboardTestState(t)

		called := false
		client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				called = true
				return nil, errors.New("should not be called")
			}),
		}
		skillTestCacheMu.Lock()
		skillTestCaches[5] = "cached-level-5"
		skillTestCacheMu.Unlock()

		got, err := fetchLeaderboard(true, 5)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "cached-level-5" {
			t.Errorf("got %q, want %q", got, "cached-level-5")
		}
		if called {
			t.Errorf("expected cache hit to skip HTTP call")
		}
	})
}

func TestConcurrentLeaderboardRetrieval_GoroutineErrorDoesNotCrash(t *testing.T) {
	resetLeaderboardTestState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/guan/pop/13/" {
			http.Error(w, "upstream failure", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "ok:%s", r.URL.Path)
	}))
	defer srv.Close()

	client = srv.Client()
	LeaderboardURL = srv.URL + "/guan/pop/"

	leaderboards, err := concurrentLeaderboardRetrieval(false)
	if err == nil {
		t.Fatalf("expected error when level 13 fails, got leaderboards=%v", leaderboards)
	}
	if !strings.Contains(err.Error(), "pop level 13") {
		t.Errorf("error %q should identify failing pop level 13", err.Error())
	}
}

func TestConcurrentLeaderboardRetrieval_SuccessAndRaceSafety(t *testing.T) {
	resetLeaderboardTestState(t)

	var mu sync.Mutex
	counts := make(map[string]int)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		attempt := counts[r.URL.Path]
		mu.Unlock()

		// Simulate transient 429 on first request for even-numbered paths.
		trimmed := strings.Trim(r.URL.Path, "/")
		parts := strings.Split(trimmed, "/")
		if len(parts) > 0 {
			if lvl, err := strconv.Atoi(parts[len(parts)-1]); err == nil && lvl%2 == 0 && attempt == 1 {
				http.Error(w, "slow down", http.StatusTooManyRequests)
				return
			}
		}

		fmt.Fprintf(w, "data-for-%s", r.URL.Path)
	}))
	defer srv.Close()

	client = srv.Client()
	LeaderboardURL = srv.URL + "/guan/pop/"

	// Run two concurrent retrievals to exercise cache/map synchronization under -race.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	results := make([]map[int]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = concurrentLeaderboardRetrieval(false)
		}(i)
	}
	wg.Wait()

	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent retrieval %d failed: %v", i, errs[i])
		}
		if len(results[i]) != numSkillTestLevels {
			t.Fatalf("retrieval %d returned %d levels, want %d", i, len(results[i]), numSkillTestLevels)
		}
		for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
			want := fmt.Sprintf("data-for-/guan/pop/%d/", lvl)
			if results[i][lvl] != want {
				t.Errorf("retrieval %d level %d = %q, want %q", i, lvl, results[i][lvl], want)
			}
		}
	}

	// Verify cached files were written to CacheDir.
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		path := filepath.Join(CacheDir, fmt.Sprintf("pop_%d.txt", lvl))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("expected cached file %s: %v", path, err)
			continue
		}
		want := fmt.Sprintf("data-for-/guan/pop/%d/", lvl)
		if string(data) != want {
			t.Errorf("file %s = %q, want %q", path, string(data), want)
		}
	}
}

func TestEnsureSession_DeduplicatesConcurrentRelogin(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			loginCalls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	origClient, origHome, origLogin, origLoginWQ := client, HomeURL, LoginURL, LoginWQURL
	t.Cleanup(func() { client, HomeURL, LoginURL, LoginWQURL = origClient, origHome, origLogin, origLoginWQ })

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client = &http.Client{Jar: jar}
	HomeURL = srv.URL + "/home/"
	LoginURL = srv.URL + "/login/"
	LoginWQURL = srv.URL + "/wq/login/"

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ensureSession(); err != nil {
				t.Errorf("ensureSession() failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login called %d times, want 1", got)
	}
}
