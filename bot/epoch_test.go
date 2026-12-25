package bot

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLeaderboardEpoch_RefreshesAfterTransientFailure(t *testing.T) {
	var failLevel13 atomic.Bool
	failLevel13.Store(true)
	var leaderboardHits atomic.Int32

	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/u/carol/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-c", Path: "/"})
			fmt.Fprint(w, `<span class="staruser" userid="303"></span><input name="csrfmiddlewaretoken" value="mid-c">`)
		case r.URL.Path == "/attionuser/":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
			leaderboardHits.Add(1)
			if r.URL.Path == "/guan/pop/13/" && failLevel13.Load() {
				http.Error(w, "upstream failure", http.StatusNotFound)
				return
			}
			fmt.Fprint(w, `"carol", a b c d e 10, g 22,`)
		default:
			http.NotFound(w, r)
		}
	}), true)
	seedCachedLeaderboards(t, b, "stale-without-carol")

	// First query adds carol to friend cache, then fails on level 13.
	resp1 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp1, makeSlashInteraction("user-1", "profile", strOpt("username", "carol"), boolOpt("truncate", true)))
	if _, ok := b.getUserIDFromFriendCache("carol"); !ok {
		t.Fatal("expected carol in friend cache")
	}

	// Second query must still refresh all 22 levels instead of serving stale cache.
	failLevel13.Store(false)
	leaderboardHits.Store(0)
	resp2 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp2, makeSlashInteraction("user-1", "profile", strOpt("username", "carol"), boolOpt("truncate", true)))
	if got := leaderboardHits.Load(); got != numSkillTestLevels {
		t.Errorf("recovery leaderboard hits = %d, want %d", got, numSkillTestLevels)
	}
	if !strings.Contains(resp2.lastContent(), "Highest Level Passed: 7D") {
		t.Errorf("expected fresh stats for carol, got %q", resp2.lastContent())
	}

	// Third query uses cache with zero HTTP requests.
	leaderboardHits.Store(0)
	resp3 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp3, makeSlashInteraction("user-1", "profile", strOpt("username", "carol"), boolOpt("truncate", true)))
	if got := leaderboardHits.Load(); got != 0 {
		t.Errorf("cached leaderboard hits = %d, want 0", got)
	}
}

func TestLeaderboardEpoch_RefreshesAfterCompareSecondUserTypo(t *testing.T) {
	var leaderboardHits atomic.Int32
	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/u/dave/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-d", Path: "/"})
			fmt.Fprint(w, `<span class="staruser" userid="404"></span><input name="csrfmiddlewaretoken" value="mid-d">`)
		case r.URL.Path == "/attionuser/":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/guan/pop/"):
			leaderboardHits.Add(1)
			fmt.Fprint(w, `"dave", a b c d e 9, g 35,`)
		default:
			http.NotFound(w, r)
		}
	}), true)
	seedCachedLeaderboards(t, b, "stale-without-dave")

	// Compare adds dave, then fails on missing second user before refreshing.
	resp1 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp1, makeSlashInteraction("user-1", "compare", strOpt("user1", "dave"), strOpt("user2", "ghost")))
	if leaderboardHits.Load() != 0 {
		t.Fatalf("expected 0 leaderboard hits on typo compare, got %d", leaderboardHits.Load())
	}

	// Next profile lookup for dave must refresh leaderboards.
	resp2 := &fakeInteractionResponder{}
	b.handleInteraction(context.Background(), resp2, makeSlashInteraction("user-1", "profile", strOpt("username", "dave"), boolOpt("truncate", true)))
	if got := leaderboardHits.Load(); got != numSkillTestLevels {
		t.Errorf("leaderboard hits = %d, want %d", got, numSkillTestLevels)
	}
	if !strings.Contains(resp2.lastContent(), "Highest Level Passed: 7D") {
		t.Errorf("expected fresh stats for dave, got %q", resp2.lastContent())
	}
}

func TestLeaderboardEpoch_SnapshotsBeforeFetchStart(t *testing.T) {
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var onceInFlight sync.Once
	var hits atomic.Int32

	b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
			hits.Add(1)
			if r.URL.Path == "/guan/pop/1/" {
				onceInFlight.Do(func() {
					close(inFlight)
					<-release
				})
			}
			fmt.Fprint(w, `"erin", a b c d e 10, g 19,`)
			return
		}
		http.NotFound(w, r)
	}), true)

	// Start a refresh while friendEpoch is 0.
	errCh := make(chan error, 1)
	go func() {
		_, err := b.concurrentLeaderboardRetrieval(context.Background(), false)
		errCh <- err
	}()

	<-inFlight
	// Add a new friend mid-flight (friendEpoch becomes 1).
	if err := b.addToFriendCache("erin", "505"); err != nil {
		t.Fatalf("addToFriendCache: %v", err)
	}
	close(release)

	if err := <-errCh; err != nil {
		t.Fatalf("initial refresh failed: %v", err)
	}

	// Because the finished refresh started at epoch 0, cached retrieval must refresh for epoch 1.
	hits.Store(0)
	if _, err := b.concurrentLeaderboardRetrieval(context.Background(), true); err != nil {
		t.Fatalf("second retrieval failed: %v", err)
	}
	if got := hits.Load(); got != numSkillTestLevels {
		t.Errorf("post-friend-add hits = %d, want %d", got, numSkillTestLevels)
	}
}
