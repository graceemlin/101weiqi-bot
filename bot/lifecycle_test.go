package bot

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bwmarrin/discordgo"
)

type fakeDiscordSession struct {
	mu          sync.Mutex
	onOpen      func()
	onClose     func()
	removed     bool
	openErr     error
	closeErr    error
	intents     discordgo.Intent
	msgHandlers []func(*discordgo.Session, *discordgo.MessageCreate)
}

func (f *fakeDiscordSession) AddHandler(handler any) func() {
	f.mu.Lock()
	if h, ok := handler.(func(*discordgo.Session, *discordgo.MessageCreate)); ok {
		f.msgHandlers = append(f.msgHandlers, h)
	}
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.removed = true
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
