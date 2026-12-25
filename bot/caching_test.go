package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func resetCacheTestState(t *testing.T) {
	t.Helper()
	origCacheFile := CacheFile
	origCacheDir := CacheDir

	friendCacheMu.Lock()
	origFriends := cachedFriendsMap
	cachedFriendsMap = make(map[string]string)
	friendCacheMu.Unlock()

	skillTestCacheMu.Lock()
	origSkill := skillTestCaches
	skillTestCaches = make(map[int]string)
	skillTestCacheMu.Unlock()

	t.Cleanup(func() {
		CacheFile = origCacheFile
		CacheDir = origCacheDir

		friendCacheMu.Lock()
		cachedFriendsMap = origFriends
		friendCacheMu.Unlock()

		skillTestCacheMu.Lock()
		skillTestCaches = origSkill
		skillTestCacheMu.Unlock()
	})
}

func TestFriendCache_RoundTripAndMissingFile(t *testing.T) {
	resetCacheTestState(t)

	dir := t.TempDir()
	CacheFile = filepath.Join(dir, "nested", "friends.txt")

	// Missing file should not return an error.
	if err := loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache on missing file: %v", err)
	}

	if err := addToFriendCache("alice", "1001"); err != nil {
		t.Fatalf("addToFriendCache(alice): %v", err)
	}
	if err := addToFriendCache("bob", "1002"); err != nil {
		t.Fatalf("addToFriendCache(bob): %v", err)
	}

	// Append a malformed line to ensure loader ignores it safely.
	f, err := os.OpenFile(CacheFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("opening CacheFile: %v", err)
	}
	_, _ = f.WriteString("malformed-line\n:emptyuser\nemptyid:\n")
	_ = f.Close()

	// Clear in-memory map and reload from disk.
	friendCacheMu.Lock()
	cachedFriendsMap = make(map[string]string)
	friendCacheMu.Unlock()

	if err := loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache: %v", err)
	}

	if id, ok := getUserIDFromFriendCache("alice"); !ok || id != "1001" {
		t.Errorf("alice = (%q, %v), want (1001, true)", id, ok)
	}
	if id, ok := getUserIDFromFriendCache("bob"); !ok || id != "1002" {
		t.Errorf("bob = (%q, %v), want (1002, true)", id, ok)
	}
	if _, ok := getUserIDFromFriendCache("malformed-line"); ok {
		t.Errorf("malformed line should not be loaded")
	}

	// Ensure no temporary files were left behind.
	entries, err := os.ReadDir(filepath.Dir(CacheFile))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "friends.txt" {
		t.Errorf("unexpected files in cache dir: %v", entries)
	}
}

func TestSkillTestCache_RoundTripIncludingLargeSingleLine(t *testing.T) {
	resetCacheTestState(t)

	CacheDir = t.TempDir()

	// Larger than bufio.Scanner's default 64KB token limit to verify os.ReadFile handles long minified HTML lines.
	largePayload := strings.Repeat(`"user", 1 2 3 4 5 10, 7 12, `, 4000)
	if err := addToSkillTestCache(1, largePayload); err != nil {
		t.Fatalf("addToSkillTestCache(1): %v", err)
	}
	if err := addToSkillTestCache(22, "level-22-content"); err != nil {
		t.Fatalf("addToSkillTestCache(22): %v", err)
	}

	skillTestCacheMu.Lock()
	skillTestCaches = make(map[int]string)
	skillTestCacheMu.Unlock()

	if err := loadSkillTestCaches(); err != nil {
		t.Fatalf("loadSkillTestCaches: %v", err)
	}

	got1, ok := getLocalLeaderboard(1)
	if !ok || got1 != largePayload {
		t.Errorf("level 1 round-trip mismatch: ok=%v len=%d want=%d", ok, len(got1), len(largePayload))
	}
	got22, ok := getLocalLeaderboard(22)
	if !ok || got22 != "level-22-content" {
		t.Errorf("level 22 = (%q, %v), want (level-22-content, true)", got22, ok)
	}
	if _, ok := getLocalLeaderboard(2); ok {
		t.Errorf("expected level 2 to be absent")
	}
}

func TestCaches_ConcurrentAccess(t *testing.T) {
	resetCacheTestState(t)

	dir := t.TempDir()
	CacheFile = filepath.Join(dir, "friends.txt")
	CacheDir = filepath.Join(dir, "leaderboards")

	var wg sync.WaitGroup
	for i := 1; i <= 10; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			user := fmt.Sprintf("user_%d", n)
			id := fmt.Sprintf("%d", 1000+n)
			if err := addToFriendCache(user, id); err != nil {
				t.Errorf("addToFriendCache(%s): %v", user, err)
			}
			_, _ = getUserIDFromFriendCache(user)
		}(i)

		go func(n int) {
			defer wg.Done()
			if err := addToSkillTestCache(n, fmt.Sprintf("board_%d", n)); err != nil {
				t.Errorf("addToSkillTestCache(%d): %v", n, err)
			}
			_, _ = getLocalLeaderboard(n)
		}(i)
	}
	wg.Wait()
}
