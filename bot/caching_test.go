package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestCacheBot(t *testing.T, cacheDir, cacheFile string) *Bot {
	t.Helper()
	b, err := New(Config{
		CacheDir:  cacheDir,
		CacheFile: cacheFile,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return b
}

func TestFriendCache_RoundTripAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	cacheFile := filepath.Join(dir, "nested", "friends.txt")
	b := newTestCacheBot(t, "", cacheFile)

	// Missing file should not return an error.
	if err := b.loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache on missing file: %v", err)
	}

	if err := b.addToFriendCache("alice", "1001"); err != nil {
		t.Fatalf("addToFriendCache(alice): %v", err)
	}
	if err := b.addToFriendCache("bob", "1002"); err != nil {
		t.Fatalf("addToFriendCache(bob): %v", err)
	}

	// Append a malformed line to ensure loader ignores it safely.
	f, err := os.OpenFile(cacheFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("opening CacheFile: %v", err)
	}
	_, _ = f.WriteString("malformed-line\n:emptyuser\nemptyid:\n")
	_ = f.Close()

	// Reload into a fresh Bot instance to verify disk persistence and instance isolation.
	reloaded := newTestCacheBot(t, "", cacheFile)
	if err := reloaded.loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache: %v", err)
	}

	if id, ok := reloaded.getUserIDFromFriendCache("alice"); !ok || id != "1001" {
		t.Errorf("alice = (%q, %v), want (1001, true)", id, ok)
	}
	if id, ok := reloaded.getUserIDFromFriendCache("bob"); !ok || id != "1002" {
		t.Errorf("bob = (%q, %v), want (1002, true)", id, ok)
	}
	if _, ok := reloaded.getUserIDFromFriendCache("malformed-line"); ok {
		t.Errorf("malformed line should not be loaded")
	}

	// Ensure no temporary files were left behind.
	entries, err := os.ReadDir(filepath.Dir(cacheFile))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "friends.txt" {
		t.Errorf("unexpected files in cache dir: %v", entries)
	}
}

func TestSkillTestCache_RoundTripIncludingLargeSingleLine(t *testing.T) {
	cacheDir := t.TempDir()
	b := newTestCacheBot(t, cacheDir, "")

	// Larger than bufio.Scanner's default 64KB token limit to verify os.ReadFile handles long minified HTML lines.
	largePayload := strings.Repeat(`"user", 1 2 3 4 5 10, 7 12, `, 4000)
	if err := b.addToSkillTestCache(1, largePayload); err != nil {
		t.Fatalf("addToSkillTestCache(1): %v", err)
	}
	if err := b.addToSkillTestCache(22, "level-22-content"); err != nil {
		t.Fatalf("addToSkillTestCache(22): %v", err)
	}

	reloaded := newTestCacheBot(t, cacheDir, "")
	if err := reloaded.loadSkillTestCaches(); err != nil {
		t.Fatalf("loadSkillTestCaches: %v", err)
	}

	got1, ok := reloaded.getLocalLeaderboard(1)
	if !ok || got1 != largePayload {
		t.Errorf("level 1 round-trip mismatch: ok=%v len=%d want=%d", ok, len(got1), len(largePayload))
	}
	got22, ok := reloaded.getLocalLeaderboard(22)
	if !ok || got22 != "level-22-content" {
		t.Errorf("level 22 = (%q, %v), want (level-22-content, true)", got22, ok)
	}
	if _, ok := reloaded.getLocalLeaderboard(2); ok {
		t.Errorf("expected level 2 to be absent")
	}
}

func TestCaches_ConcurrentAccessAndInstanceIsolation(t *testing.T) {
	dir := t.TempDir()
	b1 := newTestCacheBot(t, filepath.Join(dir, "leaderboards"), filepath.Join(dir, "friends.txt"))
	b2 := newTestCacheBot(t, "", "")

	var wg sync.WaitGroup
	for i := 1; i <= 10; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			user := fmt.Sprintf("user_%d", n)
			id := fmt.Sprintf("%d", 1000+n)
			if err := b1.addToFriendCache(user, id); err != nil {
				t.Errorf("addToFriendCache(%s): %v", user, err)
			}
			_, _ = b1.getUserIDFromFriendCache(user)
		}(i)

		go func(n int) {
			defer wg.Done()
			if err := b1.addToSkillTestCache(n, fmt.Sprintf("board_%d", n)); err != nil {
				t.Errorf("addToSkillTestCache(%d): %v", n, err)
			}
			_, _ = b1.getLocalLeaderboard(n)
		}(i)
	}
	wg.Wait()

	if _, found := b2.getUserIDFromFriendCache("user_1"); found {
		t.Errorf("separate Bot instance should not share friend cache state")
	}
	if _, found := b2.getLocalLeaderboard(1); found {
		t.Errorf("separate Bot instance should not share skill test cache state")
	}
}
