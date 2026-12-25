package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bwmarrin/discordgo"
)

type fakeDiscordSession struct {
	mu                  sync.Mutex
	onOpen              func()
	onClose             func()
	removedCount        int
	openErr             error
	closeErr            error
	intents             discordgo.Intent
	readyHandlers       []func(*discordgo.Session, *discordgo.Ready)
	interactionHandlers []func(*discordgo.Session, *discordgo.InteractionCreate)
}

func (f *fakeDiscordSession) AddHandler(handler any) func() {
	f.mu.Lock()
	switch h := handler.(type) {
	case func(*discordgo.Session, *discordgo.Ready):
		f.readyHandlers = append(f.readyHandlers, h)
	case func(*discordgo.Session, *discordgo.InteractionCreate):
		f.interactionHandlers = append(f.interactionHandlers, h)
	}
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.removedCount++
		f.mu.Unlock()
	}
}

func (f *fakeDiscordSession) SetIntents(intents discordgo.Intent) {
	f.mu.Lock()
	f.intents = intents
	f.mu.Unlock()
}

func (f *fakeDiscordSession) Open() error {
	if f.onOpen != nil {
		f.onOpen()
	}
	return f.openErr
}

func (f *fakeDiscordSession) Close() error {
	if f.onClose != nil {
		f.onClose()
	}
	return f.closeErr
}

type closeIdleTrackingTransport struct {
	base      http.RoundTripper
	closeIdle atomic.Int32
}

func (t *closeIdleTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *closeIdleTrackingTransport) CloseIdleConnections() {
	t.closeIdle.Add(1)
}

func TestRun_ShutdownClosesSessionBeforeDrainingHandlers(t *testing.T) {
	opened := make(chan struct{})
	handlerStarted := make(chan struct{})
	closeCalled := make(chan struct{})

	var eventsMu sync.Mutex
	var events []string
	record := func(ev string) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}

	tr := &closeIdleTrackingTransport{
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("unexpected HTTP call")
		}),
	}
	b, err := New(Config{
		BotToken:   "test-token",
		HTTPClient: &http.Client{Transport: tr},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	fake := &fakeDiscordSession{
		onOpen: func() { close(opened) },
		onClose: func() {
			record("session.Close")
			close(closeCalled)
		},
	}
	b.sessionFactory = func(string) (discordSession, error) { return fake, nil }

	ctx, cancel := context.WithCancel(context.Background())
	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- b.Run(ctx)
	}()

	<-opened

	// Simulate an active handler tracked by handlerWG that waits for shutdown.
	b.handlerMu.Lock()
	b.handlerWG.Add(1)
	b.handlerMu.Unlock()
	go func() {
		defer b.handlerWG.Done()
		close(handlerStarted)
		<-closeCalled
		record("handler.Done")
	}()

	<-handlerStarted
	cancel()

	if err := <-runErrCh; err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	eventsMu.Lock()
	gotEvents := append([]string(nil), events...)
	eventsMu.Unlock()
	if len(gotEvents) != 2 || gotEvents[0] != "session.Close" || gotEvents[1] != "handler.Done" {
		t.Errorf("shutdown order = %v, want [session.Close handler.Done]", gotEvents)
	}
	if tr.closeIdle.Load() != 1 {
		t.Errorf("CloseIdleConnections calls = %d, want 1", tr.closeIdle.Load())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.intents != discordgo.IntentsGuilds {
		t.Errorf("intents = %v, want %v", fake.intents, discordgo.IntentsGuilds)
	}
	if len(fake.readyHandlers) != 1 || len(fake.interactionHandlers) != 1 || fake.removedCount != 2 {
		t.Errorf("handlers = (ready=%d, interaction=%d, removed=%d), want (1, 1, 2)",
			len(fake.readyHandlers), len(fake.interactionHandlers), fake.removedCount)
	}
}

func TestCommandTimeout_CancelsSlowLeaderboardFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}

		b, err := New(Config{
			CacheDir:       t.TempDir(),
			LeaderboardURL: "http://example.test/guan/pop/",
			CommandTimeout: 2 * time.Second,
			HTTPClient:     httpClient,
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		ctx, cancel := b.commandContext(context.Background())
		defer cancel()

		start := time.Now()
		_, err = b.concurrentLeaderboardRetrieval(ctx, false)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed != 2*time.Second {
			t.Errorf("elapsed = %v, want 2s virtual time", elapsed)
		}
	})
}

func TestFetchProfilePage_Only404WrapsNotFound(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		wantNotFound bool
		wantReplySub string
	}{
		{"404 wraps errProfileNotFound", http.StatusNotFound, true, "not found"},
		{"429 does not wrap errProfileNotFound", http.StatusTooManyRequests, false, "Error fetching profile."},
		{"503 does not wrap errProfileNotFound", http.StatusServiceUnavailable, false, "Error fetching profile."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "status error", tc.status)
			}), true)

			_, err := b.fetchProfilePage(context.Background(), "alice")
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := errors.Is(err, errProfileNotFound); got != tc.wantNotFound {
				t.Errorf("errors.Is(err, errProfileNotFound) = %v, want %v (err=%v)", got, tc.wantNotFound, err)
			}

			resp := &fakeInteractionResponder{}
			b.handleInteraction(context.Background(), resp, makeSlashInteraction("user-1", "profile", strOpt("username", "alice")))
			if len(resp.edits) != 1 || !strings.Contains(resp.edits[0].content, tc.wantReplySub) {
				t.Errorf("edits = %+v, want substring %q", resp.edits, tc.wantReplySub)
			}
		})
	}
}

func TestCaching_IgnoresEmptyPopFileAndInitCleansStaleTemps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	cacheFile := filepath.Join(cacheDir, "friends.txt")
	histFile := filepath.Join(cacheDir, "histogram.png")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	// Write one empty pop_1.txt, one valid pop_2.txt, and stale temp files.
	if err := os.WriteFile(filepath.Join(cacheDir, "pop_1.txt"), []byte("   \n"), 0o600); err != nil {
		t.Fatalf("WriteFile pop_1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "pop_2.txt"), []byte("valid-level-2"), 0o600); err != nil {
		t.Fatalf("WriteFile pop_2: %v", err)
	}
	staleFiles := []string{
		filepath.Join(cacheDir, "pop_1.tmp.12345"),
		filepath.Join(cacheDir, "friends.txt.tmp.67890"),
		filepath.Join(cacheDir, "histogram.png.tmp.abcde"),
	}
	for _, p := range staleFiles {
		if err := os.WriteFile(p, []byte("orphan"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", p, err)
		}
	}
	unrelatedTemp := filepath.Join(cacheDir, "other.tmp.99999")
	if err := os.WriteFile(unrelatedTemp, []byte("keep"), 0o600); err != nil {
		t.Fatalf("WriteFile %s: %v", unrelatedTemp, err)
	}

	b, err := New(Config{
		CacheDir:      cacheDir,
		CacheFile:     cacheFile,
		HistogramFile: histFile,
		LoginURL:      srv.URL + "/login/",
		LoginWQURL:    srv.URL + "/wq/login/",
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := b.Init(); err != nil {
		t.Fatalf("Init(): %v", err)
	}

	if _, found := b.getLocalLeaderboard(1); found {
		t.Error("empty pop_1.txt was loaded instead of ignored")
	}
	if got, found := b.getLocalLeaderboard(2); !found || got != "valid-level-2" {
		t.Errorf("pop_2 = (%q, %v), want (valid-level-2, true)", got, found)
	}
	for _, p := range staleFiles {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stale temp file %s still exists (stat err=%v)", p, err)
		}
	}
	if _, err := os.Stat(unrelatedTemp); err != nil {
		t.Errorf("unrelated temp file %s was removed (stat err=%v)", unrelatedTemp, err)
	}
}

func TestInit_Paths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("succeeds in memory when CacheDir and CacheFile are empty", func(t *testing.T) {
		b, err := New(Config{
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Init(); err != nil {
			t.Fatalf("Init(): %v", err)
		}
	})

	t.Run("fails when CacheFile points to a directory", func(t *testing.T) {
		b, err := New(Config{
			CacheFile:  t.TempDir(),
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Init(); err == nil || !strings.Contains(err.Error(), "loading friend cache") {
			t.Fatalf("Init() error = %v, want loading friend cache error", err)
		}
	})

	t.Run("fails when CacheDir points to an existing regular file", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		b, err := New(Config{
			CacheDir:   filePath,
			LoginURL:   srv.URL + "/login/",
			LoginWQURL: srv.URL + "/wq/login/",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Init(); err == nil || !strings.Contains(err.Error(), "creating cache directory") {
			t.Fatalf("Init() error = %v, want creating cache directory error", err)
		}
	})
}

func TestRun_ErrorPaths(t *testing.T) {
	t.Run("rejects empty bot token", func(t *testing.T) {
		b, err := New(Config{BotToken: "   "})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "bot token") {
			t.Fatalf("Run() error = %v, want bot token error", err)
		}
	})

	t.Run("returns session creation error", func(t *testing.T) {
		b, err := New(Config{BotToken: "tok"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		b.sessionFactory = func(string) (discordSession, error) {
			return nil, errors.New("factory boom")
		}
		if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "creating Discord session") {
			t.Fatalf("Run() error = %v, want creating Discord session error", err)
		}
	})

	t.Run("removes handlers when Open fails", func(t *testing.T) {
		b, err := New(Config{BotToken: "tok"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		fake := &fakeDiscordSession{openErr: errors.New("gateway down")}
		b.sessionFactory = func(string) (discordSession, error) { return fake, nil }

		if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "opening Discord session") {
			t.Fatalf("Run() error = %v, want opening Discord session error", err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.removedCount != 2 {
			t.Errorf("removedCount = %d, want 2", fake.removedCount)
		}
	})

	t.Run("returns Close error and ignores late interaction callbacks", func(t *testing.T) {
		b, err := New(Config{BotToken: "tok"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		opened := make(chan struct{})
		fake := &fakeDiscordSession{
			onOpen:   func() { close(opened) },
			closeErr: errors.New("close boom"),
		}
		b.sessionFactory = func(string) (discordSession, error) { return fake, nil }

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- b.Run(ctx) }()

		<-opened
		cancel()
		if err := <-errCh; err == nil || !strings.Contains(err.Error(), "closing Discord session") {
			t.Fatalf("Run() error = %v, want closing Discord session error", err)
		}

		// Calling onInteractionCreate after shutdown returns without touching handlerWG.
		b.onInteractionCreate(nil, makeSlashInteraction("user-1", "help"))
	})
}
