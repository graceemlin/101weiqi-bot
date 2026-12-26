package bot

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

func writeFileAtomic(path string, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating directory: %w", err)
	}

	tempFile, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("creating temporary file: %w", err)
	}
	tempPath := tempFile.Name()
	closed := false
	cleanupTemp := true
	defer func() {
		if !closed {
			_ = tempFile.Close()
		}
		if cleanupTemp {
			_ = os.Remove(tempPath)
		}
	}()

	if err := write(tempFile); err != nil {
		return err
	}
	if err := tempFile.Sync(); err != nil {
		return fmt.Errorf("syncing temporary file: %w", err)
	}
	closed = true
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("closing temporary file: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("renaming temporary file: %w", err)
	}
	cleanupTemp = false
	return nil
}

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

	if err := writeFileAtomic(b.cfg.CacheFile, func(w io.Writer) error {
		friendWriter := bufio.NewWriter(w)
		for username, userID := range friends {
			if _, err := fmt.Fprintf(friendWriter, "%s:%s\n", username, userID); err != nil {
				return fmt.Errorf("writing entry: %w", err)
			}
		}
		if err := friendWriter.Flush(); err != nil {
			return fmt.Errorf("flushing file: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("saving friend cache: %w", err)
	}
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

	cachePath := filepath.Join(b.cfg.CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))
	if err := writeFileAtomic(cachePath, func(w io.Writer) error {
		if _, err := io.WriteString(w, leaderboardText); err != nil {
			return fmt.Errorf("writing file: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("saving leaderboard cache: %w", err)
	}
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
