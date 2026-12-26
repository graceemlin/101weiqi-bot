package bot

import (
	"context"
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
	"testing/synctest"
	"time"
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

func newTestLeaderboardBot(t *testing.T, httpClient *http.Client, leaderboardURL string) *Bot {
	t.Helper()
	b, err := New(Config{
		CacheDir:       t.TempDir(),
		LeaderboardURL: leaderboardURL,
		HTTPClient:     httpClient,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	b.sleep = func(time.Duration) {}
	return b
}

func TestNew_ConfigValidationAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"negative HTTPTimeout", Config{HTTPTimeout: -time.Second}},
		{"negative RetryBaseDelay", Config{RetryBaseDelay: -time.Millisecond}},
		{"negative RetryMaxDelay", Config{RetryMaxDelay: -time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); err == nil {
				t.Fatalf("New(%+v) expected error, got nil", tc.cfg)
			}
		})
	}

	b, err := New(Config{
		RetryBaseDelay: 500 * time.Millisecond,
		RetryMaxDelay:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}
	if b.cfg.RetryMaxDelay != 500*time.Millisecond {
		t.Errorf("RetryMaxDelay = %v, want clamped to %v", b.cfg.RetryMaxDelay, 500*time.Millisecond)
	}
	if b.cfg.LeaderboardURL != defaultLeaderboardURL {
		t.Errorf("LeaderboardURL = %q, want %q", b.cfg.LeaderboardURL, defaultLeaderboardURL)
	}
	if b.cfg.HTTPTimeout != defaultHTTPTimeout {
		t.Errorf("HTTPTimeout = %v, want %v", b.cfg.HTTPTimeout, defaultHTTPTimeout)
	}
	bSmallMax, err := New(Config{
		RetryMaxDelay: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New(small RetryMaxDelay): %v", err)
	}
	if bSmallMax.cfg.RetryMaxDelay != 50*time.Millisecond || bSmallMax.cfg.RetryBaseDelay != 50*time.Millisecond {
		t.Errorf("small RetryMaxDelay: base=%v max=%v, want both 50ms", bSmallMax.cfg.RetryBaseDelay, bSmallMax.cfg.RetryMaxDelay)
	}
	if bSmallMax.cfg.CommandCooldown != 0 {
		t.Errorf("CommandCooldown = %v, want 0 (disabled)", bSmallMax.cfg.CommandCooldown)
	}
	bSmallLoginMax, err := New(Config{
		LoginFailureMaxDelay: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("New(small LoginFailureMaxDelay): %v", err)
	}
	if bSmallLoginMax.cfg.LoginFailureMaxDelay != 10*time.Second || bSmallLoginMax.cfg.LoginFailureBaseDelay != 10*time.Second {
		t.Errorf("small LoginFailureMaxDelay: base=%v max=%v, want both 10s", bSmallLoginMax.cfg.LoginFailureBaseDelay, bSmallLoginMax.cfg.LoginFailureMaxDelay)
	}
}

func TestLeaderboardRetryDelay_ExponentialBackoffJitterAndRetryAfter(t *testing.T) {
	b, err := New(Config{
		RetryBaseDelay: 100 * time.Millisecond,
		RetryMaxDelay:  1 * time.Second,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	// Deterministic lower edge of equal jitter (rand=0.0 -> ceiling/2).
	b.randFloat64 = func() float64 { return 0.0 }
	wantMin := []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		500 * time.Millisecond, // ceiling capped at 1s -> half is 500ms
	}
	for i, want := range wantMin {
		if got := b.leaderboardRetryDelay(i+1, 0); got != want {
			t.Errorf("attempt %d (rand=0) = %v, want %v", i+1, got, want)
		}
	}

	// Deterministic upper edge of equal jitter (rand=1.0 -> ceiling).
	b.randFloat64 = func() float64 { return 1.0 }
	wantMax := []time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		800 * time.Millisecond,
		1000 * time.Millisecond, // capped at RetryMaxDelay
		1000 * time.Millisecond, // overflow-safe for large attempt numbers
	}
	for i, want := range wantMax {
		attempt := i + 1
		if i == len(wantMax)-1 {
			attempt = 100
		}
		if got := b.leaderboardRetryDelay(attempt, 0); got != want {
			t.Errorf("attempt %d (rand=1) = %v, want %v", attempt, got, want)
		}
	}

	// Retry-After overrides smaller jittered delay and is capped at RetryMaxDelay.
	b.randFloat64 = func() float64 { return 0.0 }
	if got := b.leaderboardRetryDelay(1, 350*time.Millisecond); got != 350*time.Millisecond {
		t.Errorf("retryAfter 350ms = %v, want 350ms", got)
	}
	if got := b.leaderboardRetryDelay(1, 30*time.Second); got != 1*time.Second {
		t.Errorf("retryAfter 30s = %v, want capped 1s", got)
	}

	b.randFloat64 = func() float64 { return -0.5 }
	if got := b.leaderboardRetryDelay(1, 0); got != 50*time.Millisecond {
		t.Errorf("attempt 1 (rand=-0.5) = %v, want clamped 50ms", got)
	}
	b.randFloat64 = func() float64 { return 1.5 }
	if got := b.leaderboardRetryDelay(1, 0); got != 100*time.Millisecond {
		t.Errorf("attempt 1 (rand=1.5) = %v, want clamped 100ms", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if got := parseRetryAfter("3", now); got != 3*time.Second {
		t.Errorf("parseRetryAfter(3) = %v, want 3s", got)
	}
	futureDate := now.Add(5 * time.Second).Format(http.TimeFormat)
	if got := parseRetryAfter(futureDate, now); got != 5*time.Second {
		t.Errorf("parseRetryAfter(HTTP-date) = %v, want 5s", got)
	}
	for _, huge := range []string{"999999999999999", "99999999999999999999"} {
		if got := parseRetryAfter(huge, now); got <= 0 {
			t.Errorf("parseRetryAfter(%q) = %v, want positive saturated duration", huge, got)
		}
	}
	for _, zeroCase := range []string{"", "0", "-5", "invalid", now.Add(-time.Second).Format(http.TimeFormat)} {
		if got := parseRetryAfter(zeroCase, now); got != 0 {
			t.Errorf("parseRetryAfter(%q) = %v, want 0", zeroCase, got)
		}
	}
}

func TestFetchLeaderboard_ClosesRetryResponseBodiesAndBacksOff(t *testing.T) {
	t.Run("succeeds after retries with exponential backoff and closes all bodies", func(t *testing.T) {
		var opened, closed atomic.Int32
		var attempts atomic.Int32

		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempt := attempts.Add(1)
				opened.Add(1)
				status := http.StatusTooManyRequests
				bodyText := "rate limited"
				header := make(http.Header)
				if attempt == 2 {
					header.Set("Retry-After", "1")
				}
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
					Header: header,
				}, nil
			}),
		}

		b, err := New(Config{
			CacheDir:       t.TempDir(),
			LeaderboardURL: "http://example.test/guan/pop/",
			HTTPClient:     httpClient,
			RetryBaseDelay: 100 * time.Millisecond,
			RetryMaxDelay:  1500 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		var delays []time.Duration
		b.randFloat64 = func() float64 { return 0.5 }
		b.sleep = func(d time.Duration) { delays = append(delays, d) }

		got, err := b.fetchLeaderboard(false, 3)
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
		// attempt 1: 75ms (mid of [50ms, 100ms])
		// attempt 2: Retry-After: 1s (overrides mid of [100ms, 200ms])
		// attempt 3: 300ms (mid of [200ms, 400ms])
		wantDelays := []time.Duration{
			75 * time.Millisecond,
			1 * time.Second,
			300 * time.Millisecond,
		}
		if len(delays) != len(wantDelays) {
			t.Fatalf("delays = %v, want %v", delays, wantDelays)
		}
		for i, want := range wantDelays {
			if delays[i] != want {
				t.Errorf("delay[%d] = %v, want %v", i, delays[i], want)
			}
		}
	})

	t.Run("non-retryable 4xx fails immediately without retrying", func(t *testing.T) {
		var opened, closed atomic.Int32
		var sleepCalls int

		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				opened.Add(1)
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Status:     "404 Not Found",
					Body: &trackingBody{
						reader: strings.NewReader("not found"),
						onDone: func() { closed.Add(1) },
					},
					Header: make(http.Header),
				}, nil
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")
		b.sleep = func(time.Duration) { sleepCalls++ }

		_, err := b.fetchLeaderboard(false, 4)
		if err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 error, got %v", err)
		}
		if opened.Load() != 1 || closed.Load() != 1 {
			t.Errorf("opened=%d closed=%d, want 1 and 1", opened.Load(), closed.Load())
		}
		if sleepCalls != 0 {
			t.Errorf("expected 0 retry sleeps for 404, got %d", sleepCalls)
		}
	})

	t.Run("exhausted retries closes every response body and returns error", func(t *testing.T) {
		var opened, closed atomic.Int32

		httpClient := &http.Client{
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

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		_, err := b.fetchLeaderboard(false, 7)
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
		var opened, closed atomic.Int32
		redirectErr := errors.New("simulated redirect policy failure")

		httpClient := &http.Client{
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

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		_, err := b.fetchLeaderboard(false, 2)
		if err == nil {
			t.Fatalf("expected error from redirect failure, got nil")
		}
		if closed.Load() != opened.Load() {
			t.Errorf("leaked response bodies on redirect error: closed=%d, opened=%d", closed.Load(), opened.Load())
		}
	})

	t.Run("returns cached leaderboard without HTTP request", func(t *testing.T) {
		called := false
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				called = true
				return nil, errors.New("should not be called")
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")
		b.skillTestCacheMu.Lock()
		b.skillTestCaches[5] = "cached-level-5"
		b.skillTestCacheMu.Unlock()

		got, err := b.fetchLeaderboard(true, 5)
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/guan/pop/13/" {
			http.Error(w, "upstream failure", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "ok:%s", r.URL.Path)
	}))
	defer srv.Close()

	b := newTestLeaderboardBot(t, srv.Client(), srv.URL+"/guan/pop/")

	leaderboards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
	if err == nil {
		t.Fatalf("expected error when level 13 fails, got leaderboards=%v", leaderboards)
	}
	if !strings.Contains(err.Error(), "pop level 13") {
		t.Errorf("error %q should identify failing pop level 13", err.Error())
	}
}

func TestConcurrentLeaderboardRetrieval_SuccessAndRaceSafety(t *testing.T) {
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

	b := newTestLeaderboardBot(t, srv.Client(), srv.URL+"/guan/pop/")

	// Run two concurrent retrievals to exercise cache/map synchronization under -race.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	results := make([]map[int]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = b.concurrentLeaderboardRetrieval(context.Background(), false)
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
		path := filepath.Join(b.cfg.CacheDir, fmt.Sprintf("pop_%d.txt", lvl))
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

func TestConcurrentLeaderboardRetrieval_FullCacheHit(t *testing.T) {
	var httpCalls atomic.Int32
	httpClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			httpCalls.Add(1)
			return nil, errors.New("unexpected HTTP request")
		}),
	}

	b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

	// Store all 22 levels in cache, including an empty string for level 7.
	b.skillTestCacheMu.Lock()
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		if lvl == 7 {
			b.skillTestCaches[lvl] = ""
		} else {
			b.skillTestCaches[lvl] = fmt.Sprintf("cached-level-%d", lvl)
		}
	}
	b.skillTestCacheMu.Unlock()

	got, err := b.concurrentLeaderboardRetrieval(context.Background(), true)
	if err != nil {
		t.Fatalf("concurrentLeaderboardRetrieval(true) returned error: %v", err)
	}
	if calls := httpCalls.Load(); calls != 0 {
		t.Errorf("HTTP calls = %d, want 0", calls)
	}
	if len(got) != numSkillTestLevels {
		t.Fatalf("returned %d levels, want %d", len(got), numSkillTestLevels)
	}
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		want := fmt.Sprintf("cached-level-%d", lvl)
		if lvl == 7 {
			want = ""
		}
		val, ok := got[lvl]
		if !ok {
			t.Errorf("level %d missing from returned map", lvl)
			continue
		}
		if val != want {
			t.Errorf("level %d = %q, want %q", lvl, val, want)
		}
	}

	// Change the returned map and verify that the internal cache does not change.
	got[1] = "mutated-1"
	got[7] = "mutated-7"
	delete(got, 2)

	b.skillTestCacheMu.RLock()
	defer b.skillTestCacheMu.RUnlock()
	if b.skillTestCaches[1] != "cached-level-1" {
		t.Errorf("cache[1] = %q, want %q", b.skillTestCaches[1], "cached-level-1")
	}
	if val, ok := b.skillTestCaches[2]; !ok || val != "cached-level-2" {
		t.Errorf("cache[2] = (%q, %v), want (%q, true)", val, ok, "cached-level-2")
	}
	if val, ok := b.skillTestCaches[7]; !ok || val != "" {
		t.Errorf("cache[7] = (%q, %v), want (%q, true)", val, ok, "")
	}
}

func TestConcurrentLeaderboardRetrieval_PartialCacheHit(t *testing.T) {
	missingLevels := map[int]bool{3: true, 11: true, 22: true}

	var mu sync.Mutex
	requested := make(map[int]int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/guan/pop/"), "/")
		lvl, err := strconv.Atoi(trimmed)
		if err != nil {
			http.Error(w, "bad level", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requested[lvl]++
		mu.Unlock()
		fmt.Fprintf(w, "fetched-level-%d", lvl)
	}))
	defer srv.Close()

	b := newTestLeaderboardBot(t, srv.Client(), srv.URL+"/guan/pop/")

	// Fill cache for all levels except missingLevels, including an empty-string hit.
	b.skillTestCacheMu.Lock()
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		if missingLevels[lvl] {
			continue
		}
		if lvl == 5 {
			b.skillTestCaches[lvl] = ""
		} else {
			b.skillTestCaches[lvl] = fmt.Sprintf("cached-level-%d", lvl)
		}
	}
	b.skillTestCacheMu.Unlock()

	got, err := b.concurrentLeaderboardRetrieval(context.Background(), true)
	if err != nil {
		t.Fatalf("concurrentLeaderboardRetrieval(true) returned error: %v", err)
	}
	if len(got) != numSkillTestLevels {
		t.Fatalf("returned %d levels, want %d", len(got), numSkillTestLevels)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requested) != len(missingLevels) {
		t.Errorf("requested levels = %v, want only %v", requested, missingLevels)
	}
	for lvl := range missingLevels {
		if requested[lvl] != 1 {
			t.Errorf("requested count for missing level %d = %d, want 1", lvl, requested[lvl])
		}
	}

	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		var want string
		switch {
		case missingLevels[lvl]:
			want = fmt.Sprintf("fetched-level-%d", lvl)
		case lvl == 5:
			want = ""
		default:
			want = fmt.Sprintf("cached-level-%d", lvl)
		}
		val, ok := got[lvl]
		if !ok {
			t.Errorf("level %d missing from returned map", lvl)
			continue
		}
		if val != want {
			t.Errorf("level %d = %q, want %q", lvl, val, want)
		}
	}
}

func TestConcurrentLeaderboardRetrieval_NilCacheMap(t *testing.T) {
	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/guan/pop/"), "/")
		fmt.Fprintf(w, "fetched-level-%s", trimmed)
	}))
	defer srv.Close()

	b := newTestLeaderboardBot(t, srv.Client(), srv.URL+"/guan/pop/")
	b.skillTestCacheMu.Lock()
	b.skillTestCaches = nil
	b.skillTestCacheMu.Unlock()

	got, err := b.concurrentLeaderboardRetrieval(context.Background(), true)
	if err != nil {
		t.Fatalf("concurrentLeaderboardRetrieval(true) with nil cache returned error: %v", err)
	}
	if calls := httpCalls.Load(); calls != numSkillTestLevels {
		t.Errorf("HTTP calls = %d, want %d", calls, numSkillTestLevels)
	}
	if len(got) != numSkillTestLevels {
		t.Fatalf("returned %d levels, want %d", len(got), numSkillTestLevels)
	}
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		want := fmt.Sprintf("fetched-level-%d", lvl)
		if got[lvl] != want {
			t.Errorf("level %d = %q, want %q", lvl, got[lvl], want)
		}
	}
}

func TestConcurrentLeaderboardRetrieval_DeterministicErrorOrder(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cached         bool
		prepopulateHit bool
	}{
		{name: "uncached multi-level failure", cached: false, prepopulateHit: false},
		{name: "partial cache multi-level failure", cached: true, prepopulateHit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entered sync.WaitGroup
			entered.Add(3)
			lvl19Done := make(chan struct{})
			lvl9Done := make(chan struct{})
			var once19, once9 sync.Once

			httpClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					trimmed := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/guan/pop/"), "/")
					lvl, err := strconv.Atoi(trimmed)
					if err != nil {
						return nil, fmt.Errorf("invalid path %q", req.URL.Path)
					}

					// Start all three failing requests before level 19 triggers cancel,
					// then complete them in reverse order: 19, then 9, then 2.
					switch lvl {
					case 19:
						entered.Done()
						entered.Wait()
						once19.Do(func() { close(lvl19Done) })
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Status:     "404 Not Found",
							Body:       io.NopCloser(strings.NewReader("missing 19")),
							Header:     make(http.Header),
						}, nil
					case 9:
						entered.Done()
						entered.Wait()
						<-lvl19Done
						once9.Do(func() { close(lvl9Done) })
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Status:     "404 Not Found",
							Body:       io.NopCloser(strings.NewReader("missing 9")),
							Header:     make(http.Header),
						}, nil
					case 2:
						entered.Done()
						entered.Wait()
						<-lvl9Done
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Status:     "404 Not Found",
							Body:       io.NopCloser(strings.NewReader("missing 2")),
							Header:     make(http.Header),
						}, nil
					default:
						return &http.Response{
							StatusCode: http.StatusOK,
							Status:     "200 OK",
							Body:       io.NopCloser(strings.NewReader(fmt.Sprintf("ok-%d", lvl))),
							Header:     make(http.Header),
						}, nil
					}
				}),
			}

			b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")
			if tc.prepopulateHit {
				b.skillTestCacheMu.Lock()
				for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
					if lvl == 2 || lvl == 9 || lvl == 19 {
						continue
					}
					b.skillTestCaches[lvl] = fmt.Sprintf("cached-level-%d", lvl)
				}
				b.skillTestCacheMu.Unlock()
			}

			leaderboards, err := b.concurrentLeaderboardRetrieval(context.Background(), tc.cached)
			if err == nil {
				t.Fatalf("expected error for failing levels, got nil")
			}
			if leaderboards != nil {
				t.Errorf("leaderboards = %v, want nil on error", leaderboards)
			}

			lines := strings.Split(err.Error(), "\n")
			wantPrefixes := []string{"pop level 2:", "pop level 9:", "pop level 19:"}
			if len(lines) != len(wantPrefixes) {
				t.Fatalf("error lines = %q, want %d lines", lines, len(wantPrefixes))
			}
			for i, prefix := range wantPrefixes {
				if !strings.HasPrefix(lines[i], prefix) {
					t.Errorf("error line %d = %q, want prefix %q", i, lines[i], prefix)
				}
			}

			var joined interface{ Unwrap() []error }
			if !errors.As(err, &joined) {
				t.Fatalf("error %T does not support multi-unwrap", err)
			}
			unwrapped := joined.Unwrap()
			if len(unwrapped) != len(wantPrefixes) {
				t.Fatalf("unwrapped errors = %d, want %d", len(unwrapped), len(wantPrefixes))
			}
			for i, prefix := range wantPrefixes {
				if !strings.HasPrefix(unwrapped[i].Error(), prefix) {
					t.Errorf("unwrapped[%d] = %q, want prefix %q", i, unwrapped[i].Error(), prefix)
				}
			}
		})
	}
}

type errOnReadCloser struct {
	read   func([]byte) (int, error)
	closed atomic.Int32
}

func (r *errOnReadCloser) Read(p []byte) (int, error) {
	return r.read(p)
}

func (r *errOnReadCloser) Close() error {
	r.closed.Add(1)
	return nil
}

func TestConcurrentLeaderboardRetrieval_FailFastCancelsSiblings(t *testing.T) {
	t.Run("cancels slow and retrying siblings without context cancel noise", func(t *testing.T) {
		cacheDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			slowStarted := make(chan struct{})
			retryStarted := make(chan struct{})
			var onceSlow, onceRetry sync.Once
			var slowCanceled atomic.Bool
			var retryAttempts atomic.Int32
			var opened, closed atomic.Int32

			httpClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					trimmed := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/guan/pop/"), "/")
					lvl, err := strconv.Atoi(trimmed)
					if err != nil {
						return nil, fmt.Errorf("invalid path %q", req.URL.Path)
					}

					switch lvl {
					case 1:
						onceSlow.Do(func() { close(slowStarted) })
						<-req.Context().Done()
						slowCanceled.Store(true)
						// Return a non-wrapping cancel error to test normalization.
						return nil, errors.New("net/http: request canceled")
					case 2:
						retryAttempts.Add(1)
						onceRetry.Do(func() { close(retryStarted) })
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
					case 3:
						<-slowStarted
						<-retryStarted
						opened.Add(1)
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Status:     "404 Not Found",
							Body: &trackingBody{
								reader: strings.NewReader("missing 3"),
								onDone: func() { closed.Add(1) },
							},
							Header: make(http.Header),
						}, nil
					case 4:
						<-req.Context().Done()
						return nil, req.Context().Err()
					default:
						opened.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Status:     "200 OK",
							Body: &trackingBody{
								reader: strings.NewReader(fmt.Sprintf("ok-%d", lvl)),
								onDone: func() { closed.Add(1) },
							},
							Header: make(http.Header),
						}, nil
					}
				}),
			}

			// Use default context-aware timer sleep with a long retry delay.
			b, err := New(Config{
				CacheDir:       cacheDir,
				LeaderboardURL: "http://example.test/guan/pop/",
				HTTPClient:     httpClient,
				RetryBaseDelay: 5 * time.Second,
				RetryMaxDelay:  5 * time.Second,
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}

			start := time.Now()
			leaderboards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
			elapsed := time.Since(start)

			if elapsed != 0 {
				t.Errorf("retrieval took %v virtual time, want 0 (immediate sibling cancel)", elapsed)
			}
			if err == nil {
				t.Fatalf("expected error from failing level 3, got nil")
			}
			if leaderboards != nil {
				t.Errorf("leaderboards = %v, want nil on error", leaderboards)
			}
			if !slowCanceled.Load() {
				t.Errorf("slow sibling request context was not canceled")
			}
			if got := retryAttempts.Load(); got != 1 {
				t.Errorf("retrying sibling attempts = %d, want 1", got)
			}
			if closed.Load() != opened.Load() {
				t.Errorf("leaked response bodies: closed=%d, opened=%d", closed.Load(), opened.Load())
			}
			if !strings.Contains(err.Error(), "pop level 3:") || !strings.Contains(err.Error(), "404") {
				t.Errorf("error %q did not report root level 3 404 failure", err.Error())
			}
			if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "context canceled") {
				t.Errorf("error %q included sibling context.Canceled noise", err.Error())
			}
			var joined interface{ Unwrap() []error }
			if !errors.As(err, &joined) {
				t.Fatalf("error %T does not support multi-unwrap", err)
			}
			if unwrapped := joined.Unwrap(); len(unwrapped) != 1 {
				t.Errorf("unwrapped errors = %d (%v), want 1 root error", len(unwrapped), unwrapped)
			}
		})
	})

	t.Run("all-canceled custom transport surfaces context.Canceled", func(t *testing.T) {
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return nil, context.Canceled
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		leaderboards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
		if err == nil {
			t.Fatalf("expected context.Canceled error, got nil")
		}
		if leaderboards != nil {
			t.Errorf("leaderboards = %v, want nil on error", leaderboards)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%v, context.Canceled) = false, want true", err)
		}
		if !strings.Contains(err.Error(), "pop level ") {
			t.Errorf("error %q should identify failing pop level", err.Error())
		}
	})

	t.Run("single custom transport context.Canceled is not dropped when siblings succeed", func(t *testing.T) {
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/guan/pop/5/" {
					return nil, context.Canceled
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Body:       io.NopCloser(strings.NewReader("ok")),
					Header:     make(http.Header),
				}, nil
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		leaderboards, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
		if err == nil {
			t.Fatalf("expected context.Canceled error, got nil")
		}
		if leaderboards != nil {
			t.Errorf("leaderboards = %v, want nil on error", leaderboards)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(%v, context.Canceled) = false, want true", err)
		}
		if !strings.Contains(err.Error(), "pop level 5:") {
			t.Errorf("error %q should identify failing pop level 5", err.Error())
		}
	})
}

func TestFetchLeaderboardContext_Cancellation(t *testing.T) {
	t.Run("cancels during default timer backoff without waiting full delay", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts atomic.Int32

			httpClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					return &http.Response{
						StatusCode: http.StatusServiceUnavailable,
						Status:     "503 Service Unavailable",
						Body:       io.NopCloser(strings.NewReader("unavailable")),
						Header:     make(http.Header),
					}, nil
				}),
			}

			b, err := New(Config{
				CacheDir:       t.TempDir(),
				LeaderboardURL: "http://example.test/guan/pop/",
				HTTPClient:     httpClient,
				RetryBaseDelay: 10 * time.Second,
				RetryMaxDelay:  10 * time.Second,
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			if b.sleep != nil {
				t.Fatalf("New() set b.sleep != nil, want nil for default timer sleep")
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				_, fetchErr := b.fetchLeaderboardContext(ctx, false, 1)
				errCh <- fetchErr
			}()

			// Wait deterministically until fetchLeaderboardContext blocks on sleepContext's timer.
			synctest.Wait()
			if got := attempts.Load(); got != 1 {
				t.Fatalf("attempts before cancel = %d, want 1", got)
			}

			start := time.Now()
			cancel()
			synctest.Wait()

			err = <-errCh
			if elapsed := time.Since(start); elapsed != 0 {
				t.Errorf("fetch took %v virtual time after cancel, want 0", elapsed)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
			if got := attempts.Load(); got != 1 {
				t.Errorf("attempts = %d, want 1", got)
			}
		})
	})

	t.Run("retries after default timer backoff expires normally", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts atomic.Int32

			httpClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if attempts.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Status:     "503 Service Unavailable",
							Body:       io.NopCloser(strings.NewReader("unavailable")),
							Header:     make(http.Header),
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Status:     "200 OK",
						Body:       io.NopCloser(strings.NewReader("ok-after-timer")),
						Header:     make(http.Header),
					}, nil
				}),
			}

			b, err := New(Config{
				CacheDir:       t.TempDir(),
				LeaderboardURL: "http://example.test/guan/pop/",
				HTTPClient:     httpClient,
				RetryBaseDelay: 5 * time.Second,
				RetryMaxDelay:  5 * time.Second,
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			if b.sleep != nil {
				t.Fatalf("New() set b.sleep != nil, want nil for default timer sleep")
			}

			start := time.Now()
			body, err := b.fetchLeaderboardContext(context.Background(), false, 1)
			if err != nil {
				t.Fatalf("fetchLeaderboardContext(): %v", err)
			}
			if body != "ok-after-timer" {
				t.Errorf("body = %q, want %q", body, "ok-after-timer")
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
			// Equal jitter scales RetryBaseDelay (5s) into [2.5s, 5s].
			if elapsed := time.Since(start); elapsed < 2500*time.Millisecond || elapsed > 5*time.Second {
				t.Errorf("elapsed = %v, want within [2.5s, 5s] jittered backoff", elapsed)
			}
		})
	})

	t.Run("pre-canceled context makes zero HTTP requests", func(t *testing.T) {
		var attempts atomic.Int32
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("should not run")
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := b.fetchLeaderboardContext(ctx, false, 1)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if got := attempts.Load(); got != 0 {
			t.Errorf("attempts = %d, want 0", got)
		}
	})

	t.Run("invalid URL fails immediately without retrying", func(t *testing.T) {
		var attempts atomic.Int32
		var sleepCalls atomic.Int32
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("should not run")
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/\x7f/")
		b.sleep = func(time.Duration) { sleepCalls.Add(1) }

		_, err := b.fetchLeaderboardContext(context.Background(), false, 1)
		if err == nil {
			t.Fatalf("expected error for invalid URL, got nil")
		}
		if attempts.Load() != 0 || sleepCalls.Load() != 0 {
			t.Errorf("attempts=%d sleepCalls=%d, want 0 and 0", attempts.Load(), sleepCalls.Load())
		}
	})

	t.Run("client.Do error normalizes to context.Canceled and closes body", func(t *testing.T) {
		var attempts atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		body := &errOnReadCloser{
			read: func([]byte) (int, error) { return 0, io.EOF },
		}
		httpClient := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				cancel()
				return errors.New("net/http: request canceled")
			},
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				header := make(http.Header)
				header.Set("Location", "http://example.test/other")
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Request:    req,
					Body:       body,
					Header:     header,
				}, nil
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		_, err := b.fetchLeaderboardContext(ctx, false, 1)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		// http.Client.Do closes once on CheckRedirect failure, and fetchLeaderboardContext
		// closes again on its defensive error path (ensuring >= 2 closes).
		if attempts.Load() != 1 || body.closed.Load() < 2 {
			t.Errorf("attempts=%d closed=%d, want 1 and >= 2", attempts.Load(), body.closed.Load())
		}
	})

	t.Run("io.ReadAll error normalizes to context.Canceled when context cancels", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		body := &errOnReadCloser{
			read: func([]byte) (int, error) {
				cancel()
				return 0, errors.New("stream reset")
			},
		}
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Body:       body,
					Header:     make(http.Header),
				}, nil
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")

		_, err := b.fetchLeaderboardContext(ctx, false, 1)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if body.closed.Load() != 1 {
			t.Errorf("body close count = %d, want 1", body.closed.Load())
		}
	})

	t.Run("custom sleep override stops when context cancels during sleep", func(t *testing.T) {
		var attempts, sleepCalls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Status:     "503 Service Unavailable",
					Body:       io.NopCloser(strings.NewReader("unavailable")),
					Header:     make(http.Header),
				}, nil
			}),
		}

		b := newTestLeaderboardBot(t, httpClient, "http://example.test/guan/pop/")
		b.sleep = func(time.Duration) {
			sleepCalls.Add(1)
			cancel()
		}

		_, err := b.fetchLeaderboardContext(ctx, false, 1)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if attempts.Load() != 1 || sleepCalls.Load() != 1 {
			t.Errorf("attempts=%d sleepCalls=%d, want 1 and 1", attempts.Load(), sleepCalls.Load())
		}
	})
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

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	b, err := New(Config{
		HomeURL:    srv.URL + "/home/",
		LoginURL:   srv.URL + "/login/",
		LoginWQURL: srv.URL + "/wq/login/",
		HTTPClient: &http.Client{Jar: jar},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := b.ensureSession(context.Background()); err != nil {
				t.Errorf("ensureSession() failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login called %d times, want 1", got)
	}
}

func TestEnsureSession_NilCookieJarFailsFast(t *testing.T) {
	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	b, err := New(Config{
		HomeURL:    srv.URL + "/home/",
		LoginURL:   srv.URL + "/login/",
		LoginWQURL: srv.URL + "/wq/login/",
		HTTPClient: &http.Client{Jar: nil},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	err = b.ensureSession(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cookie jar") {
		t.Fatalf("ensureSession() with nil jar = %v, want cookie jar error", err)
	}
	if httpCalls.Load() != 0 {
		t.Errorf("nil cookie jar made %d HTTP calls, want 0", httpCalls.Load())
	}
}
