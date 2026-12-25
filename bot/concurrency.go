package bot

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	numSkillTestLevels    = 22
	maxLeaderboardRetries = 5
)

var leaderboardRetryDelay = 20 * time.Millisecond

func concurrentLeaderboardRetrieval(cached bool) (map[int]string, error) {
	var waitGroup sync.WaitGroup
	leaderboards := make(map[int]string, numSkillTestLevels)
	errs := make([]error, numSkillTestLevels+1)
	var leaderboardMutex sync.Mutex

	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		// track the number of goroutines
		waitGroup.Add(1)

		// pass current pop to a goroutine
		go func(popLevel int) {
			// track the number of goroutines
			defer waitGroup.Done()

			// fetch leaderboard text
			leaderboardText, err := fetchLeaderboard(cached, popLevel)
			if err != nil {
				errs[popLevel] = fmt.Errorf("pop level %d: %w", popLevel, err)
				return
			}

			// protect map access with mutex
			leaderboardMutex.Lock()
			leaderboards[popLevel] = leaderboardText
			leaderboardMutex.Unlock()
		}(popLevel)
	}

	// wait until all goroutines in the wait group finish
	waitGroup.Wait()

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	// return the populated leaderboard map
	return leaderboards, nil
}

func fetchLeaderboard(cached bool, popLevel int) (string, error) {
	// check if a local copy of the leaderboard exists
	if cached {
		if cachedText, found := getLocalLeaderboard(popLevel); found {
			return cachedText, nil
		}
	}

	if client == nil {
		return "", errors.New("HTTP client is not initialized")
	}

	// construct pop URL
	popURL := LeaderboardURL + strconv.Itoa(popLevel) + "/"

	var lastErr error
	var lastStatus int
	var lastStatusText string

	for attempt := 0; attempt <= maxLeaderboardRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(leaderboardRetryDelay)
			log.Printf("retrying %s after %v (attempt %d/%d)", popURL, leaderboardRetryDelay, attempt, maxLeaderboardRetries)
		}

		// GET pop URL
		response, err := client.Get(popURL)
		if err != nil {
			if response != nil && response.Body != nil {
				response.Body.Close()
			}
			lastErr = err
			continue
		}

		if response.StatusCode != http.StatusOK {
			lastErr = nil
			lastStatus = response.StatusCode
			lastStatusText = response.Status
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
			continue
		}

		// convert pop URL GET response body to text
		responseBody, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			return "", fmt.Errorf("reading pop URL %s response body: %w", popURL, readErr)
		}

		leaderboardText := string(responseBody)
		// cache current leaderboard text
		if cacheErr := addToSkillTestCache(popLevel, leaderboardText); cacheErr != nil {
			log.Printf("Warning: failed to cache leaderboard for pop %d: %v", popLevel, cacheErr)
		}

		return leaderboardText, nil
	}

	if lastErr != nil {
		return "", fmt.Errorf("fetching pop URL %s: %w", popURL, lastErr)
	}
	return "", fmt.Errorf("fetching pop URL %s returned status %d %s", popURL, lastStatus, lastStatusText)
}
