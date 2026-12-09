package bot

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// CacheFile is the file path for persisting friend username-to-userID mappings.
var CacheFile string

var (
	cachedFriendsMap map[string]string
	skillTestCaches  map[int]string
)

func loadFriendCache() {
	// check if file exists
	_, err := os.Stat(CacheFile)
	if os.IsNotExist(err) {
		log.Println("No cache file to load.")
		return
	}

	// open cache file
	friendFile, err := os.OpenFile(CacheFile, os.O_RDONLY, 0o644)
	if err != nil {
		log.Fatal("Error opening friend file", err)
	}
	defer friendFile.Close()

	// scan friend info from the cache file into the friends map
	scanner := bufio.NewScanner(friendFile)
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			username := parts[0]
			userID := parts[1]
			if username != "" && userID != "" {
				cachedFriendsMap[username] = userID
			}
		}
	}

	// check for scanner errors
	if err := scanner.Err(); err != nil {
		log.Fatal("Error reading friend cache file:", err)
	}
}

func saveFriendCache() {
	// create a temporary file
	tempDirectory := filepath.Dir(CacheFile)
	tempFriendCache, err := os.CreateTemp(tempDirectory, filepath.Base(CacheFile)+".tmp")
	if err != nil {
		log.Fatal("Error creating temporary friend cache file:", err)
	}

	// write updated friend information to the temp file
	friendWriter := bufio.NewWriter(tempFriendCache)
	for username, userID := range cachedFriendsMap {
		fmt.Fprintf(friendWriter, "%s:%s\n", username, userID)
	}

	if err := friendWriter.Flush(); err != nil {
		log.Fatal("Error writing to friend file", err)
	}
	tempFriendCache.Close()

	// replace the cache file with the temp file
	if err := os.Rename(tempFriendCache.Name(), CacheFile); err != nil {
		log.Fatal("Error renaming temporary cache file:", err)
	}
}

func getUserIDFromFriendCache(username string) (string, bool) {
	userID, found := cachedFriendsMap[username]
	return userID, found
}

func addToFriendCache(username, userID string) {
	cachedFriendsMap[username] = userID
	saveFriendCache()
}

func loadSkillTestCaches() {
	for popLevel := 1; popLevel <= 22; popLevel++ {
		// construct temp cache file name
		tempCachePath := filepath.Join(CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

		// check if file exists
		_, err := os.Stat(tempCachePath)
		if os.IsNotExist(err) {
			log.Printf("Cache file for pop %d does not exist.", popLevel)
			continue
		}

		// open temp cache file for current level copy data to local leaderboard string
		tempCacheFile, err := os.Open(tempCachePath)
		if err != nil {
			log.Fatal("Error opening temp leaderboard cache file", err)
		}
		defer tempCacheFile.Close()

		var localLeaderboard strings.Builder
		scanner := bufio.NewScanner(tempCacheFile)
		for scanner.Scan() {
			localLeaderboard.WriteString(scanner.Text())
			localLeaderboard.WriteString("\n")
		}

		// check for scanner errors
		if err := scanner.Err(); err != nil {
			log.Fatal("Error reading temp cache file", err)
		}

		// populate pop to leaderboard map with cached leaderboard data
		skillTestCaches[popLevel] = localLeaderboard.String()
	}
}

func saveSkillTestCache(popLevel int, leaderboardText string) {
	// construct temp cache file name
	tempCachePath := filepath.Join(CacheDir, fmt.Sprintf("pop_%d.txt", popLevel))

	// create temp leaderboard cache file
	tempSkillTestFile, err := os.CreateTemp(CacheDir, fmt.Sprintf("pop_%d.tmp", popLevel))
	if err != nil {
		log.Fatal("Error creating temporary leaderboard cache file", err)
	}

	// write to temp leaderboard cache file
	if _, err := tempSkillTestFile.WriteString(leaderboardText); err != nil {
		log.Fatal("Error writing to temporary leaderboard cache file", err)
	}

	tempSkillTestFile.Close()

	// replace the cache file with the temp file
	if err := os.Rename(tempSkillTestFile.Name(), tempCachePath); err != nil {
		log.Fatal("Error renaming temporary leaderboard cache file", err)
	}
}

func getLocalLeaderboard(popLevel int) (string, bool) {
	leaderboardText, found := skillTestCaches[popLevel]
	return leaderboardText, found
}

func addToSkillTestCache(popLevel int, leaderboardText string) {
	skillTestCaches[popLevel] = leaderboardText
	saveSkillTestCache(popLevel, leaderboardText)
}
