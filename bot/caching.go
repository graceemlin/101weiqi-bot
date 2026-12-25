package bot

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

func (b *Bot) cleanupStaleTempFiles() {
	cleanDir := func(dir string, match func(string) bool) {
		if dir == "" {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				log.Printf("Warning: reading directory %q for temp cleanup: %v", dir, err)
			}
			return
		}
		for _, entry := range entries {
			if entry.IsDir() || !match(entry.Name()) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("Warning: removing stale temp file %q: %v", path, err)
			}
		}
	}

	if b.cfg.CacheDir != "" {
		cleanDir(b.cfg.CacheDir, func(name string) bool {
			return strings.HasPrefix(name, "pop_") && strings.Contains(name, ".tmp.")
		})
	}
	if b.cfg.CacheFile != "" {
		prefix := filepath.Base(b.cfg.CacheFile) + ".tmp."
		cleanDir(filepath.Dir(b.cfg.CacheFile), func(name string) bool {
			return strings.HasPrefix(name, prefix)
		})
	}
	if b.cfg.HistogramFile != "" {
		prefix := filepath.Base(b.cfg.HistogramFile) + ".tmp."
		cleanDir(filepath.Dir(b.cfg.HistogramFile), func(name string) bool {
			return strings.HasPrefix(name, prefix)
		})
	}
}

func (b *Bot) loadFriendCache() error {
	if b.cfg.CacheFile == "" {
		return nil
	}

	// open cache file
	friendFile, err := os.Open(b.cfg.CacheFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			log.Println("No cache file to load.")
			return nil
		}
		return fmt.Errorf("opening friend cache file: %w", err)
	}
	defer friendFile.Close()

	loaded := make(map[string]string)

	// scan friend info from the cache file into the friends map
	scanner := bufio.NewScanner(friendFile)
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			username := parts[0]
			userID := parts[1]
			if username != "" && userID != "" {
				loaded[username] = userID
			}
		}
	}

	// check for scanner errors
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading friend cache file: %w", err)
	}

	b.friendCacheMu.Lock()
	if b.cachedFriends == nil {
		b.cachedFriends = make(map[string]string, len(loaded))
	}
	for username, userID := range loaded {
		b.cachedFriends[username] = userID
	}
	b.friendCacheMu.Unlock()

	return nil
}

func (b *Bot) saveFriendCache(friends map[string]string) error {
	if b.cfg.CacheFile == "" {
		return nil
	}

	// ensure parent directory exists
	tempDirectory := filepath.Dir(b.cfg.CacheFile)
	if err := os.MkdirAll(tempDirectory, 0o700); err != nil {
		return fmt.Errorf("creating friend cache directory: %w", err)
	}

	// create a temporary file
	tempFriendCache, err := os.CreateTemp(tempDirectory, filepath.Base(b.cfg.CacheFile)+".tmp.*")
	if err != nil {
		return fmt.Errorf("creating temporary friend cache file: %w", err)
	}
	tempPath := tempFriendCache.Name()
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = os.Remove(tempPath)
		}
	}()

	// write updated friend information to the temp file
	friendWriter := bufio.NewWriter(tempFriendCache)
	for username, userID := range friends {
		if _, err := fmt.Fprintf(friendWriter, "%s:%s\n", username, userID); err != nil {
			_ = tempFriendCache.Close()
			return fmt.Errorf("writing friend cache entry: %w", err)
		}
	}

	if err := friendWriter.Flush(); err != nil {
		_ = tempFriendCache.Close()
		return fmt.Errorf("flushing friend cache file: %w", err)
	}
	if err := tempFriendCache.Sync(); err != nil {
		_ = tempFriendCache.Close()
		return fmt.Errorf("syncing temporary friend cache file: %w", err)
	}
	if err := tempFriendCache.Close(); err != nil {
		return fmt.Errorf("closing temporary friend cache file: %w", err)
	}

	// replace the cache file with the temp file
	if err := os.Rename(tempPath, b.cfg.CacheFile); err != nil {
		return fmt.Errorf("renaming temporary friend cache file: %w", err)
	}
	cleanupTemp = false

	return nil
}

func (b *Bot) getUserIDFromFriendCache(username string) (string, bool) {
	b.friendCacheMu.RLock()
	defer b.friendCacheMu.RUnlock()
	userID, found := b.cachedFriends[username]
	return userID, found
}

func (b *Bot) currentFriendEpoch() uint64 {
	b.friendCacheMu.RLock()
	defer b.friendCacheMu.RUnlock()
	return b.friendEpoch
}

func (b *Bot) needsLeaderboardRefresh() bool {
	friendEpoch := b.currentFriendEpoch()
	b.skillTestCacheMu.RLock()
	stale := b.leaderboardEpoch < friendEpoch
	b.skillTestCacheMu.RUnlock()
	return stale
}

func (b *Bot) addToFriendCache(username, userID string) error {
	b.friendWriteMu.Lock()
	defer b.friendWriteMu.Unlock()

	var snapshot map[string]string
	b.friendCacheMu.Lock()
	if b.cachedFriends == nil {
		b.cachedFriends = make(map[string]string)
	}
	if existingID, existed := b.cachedFriends[username]; !existed || existingID != userID {
		b.cachedFriends[username] = userID
		b.friendEpoch++
	}
	if b.cfg.CacheFile != "" {
		snapshot = maps.Clone(b.cachedFriends)
	}
	b.friendCacheMu.Unlock()

	if snapshot == nil {
		return nil
	}
	return b.saveFriendCache(snapshot)
}

func (b *Bot) loadSkillTestCaches() error {
	if b.cfg.CacheDir == "" {
		return nil
	}

	loaded := make(map[int]string, numSkillTestLevels)
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		cachePath := filepath.Join(b.cfg.CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

		data, err := os.ReadFile(cachePath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				log.Printf("Cache file for pop %d does not exist.", popLevel)
				continue
			}
			return fmt.Errorf("reading leaderboard cache file for pop %d: %w", popLevel, err)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			log.Printf("Cache file for pop %d is empty; ignoring.", popLevel)
			continue
		}

		loaded[popLevel] = string(data)
	}

	b.skillTestCacheMu.Lock()
	if b.skillTestCaches == nil {
		b.skillTestCaches = make(map[int]string, len(loaded))
	}
	for popLevel, text := range loaded {
		b.skillTestCaches[popLevel] = text
	}
	b.skillTestCacheMu.Unlock()

	return nil
}

func (b *Bot) saveSkillTestCache(popLevel int, leaderboardText string) error {
	if b.cfg.CacheDir == "" {
		return nil
	}

	if err := os.MkdirAll(b.cfg.CacheDir, 0o700); err != nil {
		return fmt.Errorf("creating leaderboard cache directory: %w", err)
	}

	cachePath := filepath.Join(b.cfg.CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

	// create temp leaderboard cache file
	tempSkillTestFile, err := os.CreateTemp(b.cfg.CacheDir, fmt.Sprintf("pop_%d.tmp.*", popLevel))
	if err != nil {
		return fmt.Errorf("creating temporary leaderboard cache file: %w", err)
	}
	tempPath := tempSkillTestFile.Name()
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = os.Remove(tempPath)
		}
	}()

	// write to temp leaderboard cache file
	if _, err := tempSkillTestFile.WriteString(leaderboardText); err != nil {
		_ = tempSkillTestFile.Close()
		return fmt.Errorf("writing temporary leaderboard cache file: %w", err)
	}
	if err := tempSkillTestFile.Sync(); err != nil {
		_ = tempSkillTestFile.Close()
		return fmt.Errorf("syncing temporary leaderboard cache file: %w", err)
	}
	if err := tempSkillTestFile.Close(); err != nil {
		return fmt.Errorf("closing temporary leaderboard cache file: %w", err)
	}

	// replace the cache file with the temp file
	if err := os.Rename(tempPath, cachePath); err != nil {
		return fmt.Errorf("renaming temporary leaderboard cache file: %w", err)
	}
	cleanupTemp = false

	return nil
}

func (b *Bot) getLocalLeaderboard(popLevel int) (string, bool) {
	b.skillTestCacheMu.RLock()
	defer b.skillTestCacheMu.RUnlock()
	leaderboardText, found := b.skillTestCaches[popLevel]
	return leaderboardText, found
}

func (b *Bot) skillTestWriteMutex(popLevel int) *sync.Mutex {
	if popLevel >= 1 && popLevel <= numSkillTestLevels {
		return &b.skillTestWriteMu[popLevel]
	}
	return &b.skillTestOverflowWriteMu
}

func (b *Bot) addToSkillTestCache(popLevel int, leaderboardText string) error {
	writeMu := b.skillTestWriteMutex(popLevel)
	writeMu.Lock()
	defer writeMu.Unlock()

	b.skillTestCacheMu.Lock()
	if b.skillTestCaches == nil {
		b.skillTestCaches = make(map[int]string)
	}
	b.skillTestCaches[popLevel] = leaderboardText
	b.skillTestCacheMu.Unlock()

	return b.saveSkillTestCache(popLevel, leaderboardText)
}
