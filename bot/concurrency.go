package bot

import (
	"io"
	"log"
	"strconv"
	"sync"
	"time"
)

func concurrentLeaderboardRetrieval(cached bool) map[int]string {
	var waitGroup sync.WaitGroup
	leaderboards := make(map[int]string, 22)
	var leaderboardMutex sync.Mutex

	for popLevel := 1; popLevel <= 22; popLevel++ {
		// track the number of goroutines
		waitGroup.Add(1)

		// pass current pop to a goroutine
		go func(popLevel int) {
			// track the number of go routines
			defer waitGroup.Done()

			// fetch leaderboard text
			leaderboardText := fetchLeaderboard(cached, popLevel)

			// protect map access with mutex
			leaderboardMutex.Lock()

			// populate pop_to_cached_leaderboard_text map
			leaderboards[popLevel] = leaderboardText

			leaderboardMutex.Unlock()
		}(popLevel)
	}

	// wait until all goroutines in the wait group finish
	waitGroup.Wait()

	// return the populated leaderboard map
	return leaderboards
}

func fetchLeaderboard(cached bool, popLevel int) string {
	// check if a local copy of the leaderboard exists
	if cached {
		if cachedText, found := getLocalLeaderboard(popLevel); found {
			return cachedText
		}
	}

	// construct pop URL
	popURL := LeaderboardURL + strconv.Itoa(popLevel) + "/"

	// GET pop URL
	response, err := client.Get(popURL)
	if err != nil || response.StatusCode != 200 {
		for attempt := 0; attempt < 5; attempt++ {
			time.Sleep(20 * time.Millisecond)

			// troubleshooting rate limits
			log.Println(popURL)
			log.Println("slept for 20 ms")

			response, err = client.Get(popURL)
			if err == nil && response.StatusCode == 200 {
				break
			}
		}
	}

	if err != nil {
		log.Fatal("Error fetching pop URL:", err)
	}

	if response.StatusCode != 200 {
		log.Fatalf("Fetching pop URL gives status code error: %s %d %s", popURL, response.StatusCode, response.Status)
	}
	defer response.Body.Close()

	// convert pop URL GET response body to text
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		log.Fatal(err)
	}

	leaderboardText := string(responseBody)
	// cache current leaderboard text
	addToSkillTestCache(popLevel, leaderboardText)

	// return leaderboard text
	return leaderboardText
}
