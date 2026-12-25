package bot

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// CacheFile is the file path for persisting friend username-to-userID mappings.
var CacheFile string

var (
	friendCacheMu    sync.RWMutex
	cachedFriendsMap map[string]string

	skillTestCacheMu sync.RWMutex
	skillTestCaches  map[int]string
)

func loadFriendCache() error {
	if CacheFile == "" {
		return nil
	}

	// open cache file
	friendFile, err := os.Open(CacheFile)
	if err != nil {
		if os.IsNotExist(err) {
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

	friendCacheMu.Lock()
	if cachedFriendsMap == nil {
		cachedFriendsMap = make(map[string]string, len(loaded))
	}
	for username, userID := range loaded {
		cachedFriendsMap[username] = userID
	}
	friendCacheMu.Unlock()

	return nil
}

func saveFriendCache() error {
	friendCacheMu.Lock()
	defer friendCacheMu.Unlock()
	return saveFriendCacheLocked()
}

func saveFriendCacheLocked() error {
	if CacheFile == "" {
		return nil
	}

	// ensure parent directory exists
	tempDirectory := filepath.Dir(CacheFile)
	if err := os.MkdirAll(tempDirectory, 0o755); err != nil {
		return fmt.Errorf("creating friend cache directory: %w", err)
	}

	// create a temporary file
	tempFriendCache, err := os.CreateTemp(tempDirectory, filepath.Base(CacheFile)+".tmp.*")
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
	for username, userID := range cachedFriendsMap {
		if _, err := fmt.Fprintf(friendWriter, "%s:%s\n", username, userID); err != nil {
			_ = tempFriendCache.Close()
			return fmt.Errorf("writing friend cache entry: %w", err)
		}
	}

	if err := friendWriter.Flush(); err != nil {
		_ = tempFriendCache.Close()
		return fmt.Errorf("flushing friend cache file: %w", err)
	}
	if err := tempFriendCache.Close(); err != nil {
		return fmt.Errorf("closing temporary friend cache file: %w", err)
	}

	// replace the cache file with the temp file
	if err := os.Rename(tempPath, CacheFile); err != nil {
		return fmt.Errorf("renaming temporary friend cache file: %w", err)
	}
	cleanupTemp = false

	return nil
}

func getUserIDFromFriendCache(username string) (string, bool) {
	friendCacheMu.RLock()
	defer friendCacheMu.RUnlock()
	userID, found := cachedFriendsMap[username]
	return userID, found
}

func addToFriendCache(username, userID string) error {
	friendCacheMu.Lock()
	defer friendCacheMu.Unlock()
	if cachedFriendsMap == nil {
		cachedFriendsMap = make(map[string]string)
	}
	cachedFriendsMap[username] = userID
	return saveFriendCacheLocked()
}

func loadSkillTestCaches() error {
	if CacheDir == "" {
		return nil
	}

	loaded := make(map[int]string, numSkillTestLevels)
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		cachePath := filepath.Join(CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

		data, err := os.ReadFile(cachePath)
		if err != nil {
			if os.IsNotExist(err) {
				log.Printf("Cache file for pop %d does not exist.", popLevel)
				continue
			}
			return fmt.Errorf("reading leaderboard cache file for pop %d: %w", popLevel, err)
		}

		loaded[popLevel] = string(data)
	}

	skillTestCacheMu.Lock()
	if skillTestCaches == nil {
		skillTestCaches = make(map[int]string, len(loaded))
	}
	for popLevel, text := range loaded {
		skillTestCaches[popLevel] = text
	}
	skillTestCacheMu.Unlock()

	return nil
}

func saveSkillTestCache(popLevel int, leaderboardText string) error {
	if CacheDir == "" {
		return nil
	}

	if err := os.MkdirAll(CacheDir, 0o755); err != nil {
		return fmt.Errorf("creating leaderboard cache directory: %w", err)
	}

	cachePath := filepath.Join(CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

	// create temp leaderboard cache file
	tempSkillTestFile, err := os.CreateTemp(CacheDir, fmt.Sprintf("pop_%d.tmp.*", popLevel))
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

func getLocalLeaderboard(popLevel int) (string, bool) {
	skillTestCacheMu.RLock()
	defer skillTestCacheMu.RUnlock()
	leaderboardText, found := skillTestCaches[popLevel]
	return leaderboardText, found
}

func addToSkillTestCache(popLevel int, leaderboardText string) error {
	skillTestCacheMu.Lock()
	defer skillTestCacheMu.Unlock()
	if skillTestCaches == nil {
		skillTestCaches = make(map[int]string)
	}
	skillTestCaches[popLevel] = leaderboardText
	return saveSkillTestCache(popLevel, leaderboardText)
}
