package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	numSkillTestLevels    = 22
	maxLeaderboardRetries = 5
	maxRetryAfterSeconds  = int64(math.MaxInt64 / time.Second)
)

func isRetryableStatus(statusCode int) bool {
	return statusCode == http.StatusRequestTimeout ||
		statusCode == http.StatusTooManyRequests ||
		(statusCode >= http.StatusInternalServerError && statusCode <= 599)
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(header, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		if secs >= maxRetryAfterSeconds {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(secs) * time.Second
	} else if errors.Is(err, strconv.ErrRange) && secs > 0 {
		return time.Duration(math.MaxInt64)
	}
	if t, err := http.ParseTime(header); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// leaderboardRetryDelay computes the wait before retry attempt (1-indexed)
// using capped exponential backoff with equal jitter, honoring retryAfter
// hints from 429/503 responses up to cfg.RetryMaxDelay.
func (b *Bot) leaderboardRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	base := b.cfg.RetryBaseDelay
	maxDelay := b.cfg.RetryMaxDelay
	if base <= 0 || maxDelay <= 0 {
		return 0
	}

	ceiling := base
	for i := 1; i < attempt; i++ {
		if ceiling > maxDelay/2 {
			ceiling = maxDelay
			break
		}
		ceiling *= 2
	}
	if ceiling > maxDelay {
		ceiling = maxDelay
	}

	// Equal jitter: [ceiling/2, ceiling] spreads concurrent retries while
	// preserving a non-zero lower bound against tight retry loops.
	half := ceiling / 2
	jittered := half
	if spread := ceiling - half; spread > 0 && b.randFloat64 != nil {
		r := b.randFloat64()
		if r < 0 {
			r = 0
		} else if r > 1 {
			r = 1
		}
		jittered += time.Duration(r * float64(spread))
		if jittered > ceiling {
			jittered = ceiling
		}
	}

	if retryAfter > 0 {
		if retryAfter > maxDelay {
			retryAfter = maxDelay
		}
		if retryAfter > jittered {
			return retryAfter
		}
	}

	return jittered
}

func (b *Bot) leaderboardURLFor(popLevel int) string {
	base := b.cfg.LeaderboardURL
	if base == "" {
		base = defaultLeaderboardURL
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + strconv.Itoa(popLevel) + "/"
}

func (b *Bot) sleepContext(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	if b.sleep != nil {
		b.sleep(delay)
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

func joinLeaderboardErrors(errs []error) error {
	var rootErrs []error
	hasErr := false
	for _, err := range errs {
		if err == nil {
			continue
		}
		hasErr = true
		if !errors.Is(err, context.Canceled) {
			rootErrs = append(rootErrs, err)
		}
	}
	if !hasErr {
		return nil
	}
	if len(rootErrs) > 0 {
		return errors.Join(rootErrs...)
	}
	return errors.Join(errs...)
}

func (b *Bot) concurrentLeaderboardRetrieval(ctx context.Context, cached bool) (map[int]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Snapshot friendEpoch before fetching so friends added mid-refresh stay stale.
	epochSnapshot := b.currentFriendEpoch()

	var cachedTexts [numSkillTestLevels + 1]string
	var found [numSkillTestLevels + 1]bool
	missing := numSkillTestLevels
	effectiveCached := cached

	if effectiveCached {
		// Read all cached levels under one RLock.
		b.skillTestCacheMu.RLock()
		if b.leaderboardEpoch < epochSnapshot {
			effectiveCached = false
		} else {
			for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
				if text, ok := b.skillTestCaches[popLevel]; ok {
					cachedTexts[popLevel] = text
					found[popLevel] = true
					missing--
				}
			}
		}
		b.skillTestCacheMu.RUnlock()

		if effectiveCached && missing == 0 {
			leaderboards := make(map[int]string, numSkillTestLevels)
			for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
				leaderboards[popLevel] = cachedTexts[popLevel]
			}
			return leaderboards, nil
		}
	}

	flightKey := fmt.Sprintf("leaderboard:%t:%d", effectiveCached, epochSnapshot)
	shared, err := b.leaderboardFlight.Do(ctx, b.baseContext(), flightKey, b.cfg.CommandTimeout, func(sharedCtx context.Context) (map[int]string, error) {
		return b.fetchAllLeaderboards(sharedCtx, effectiveCached, epochSnapshot, cachedTexts, found)
	})
	if err != nil {
		return nil, err
	}
	return maps.Clone(shared), nil
}

func (b *Bot) fetchAllLeaderboards(ctx context.Context, effectiveCached bool, epochSnapshot uint64, cachedTexts [numSkillTestLevels + 1]string, found [numSkillTestLevels + 1]bool) (map[int]string, error) {
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var waitGroup sync.WaitGroup
	var fetched [numSkillTestLevels + 1]string
	var errs [numSkillTestLevels + 1]error

	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		if found[popLevel] {
			continue
		}
		waitGroup.Add(1)
		go func(popLevel int) {
			defer waitGroup.Done()

			// Pass effectiveCached so stale caches are never reused after a friend add.
			leaderboardText, err := b.fetchLeaderboardContext(childCtx, effectiveCached, popLevel)
			if err != nil {
				errs[popLevel] = fmt.Errorf("pop level %d: %w", popLevel, err)
				cancel()
				return
			}
			fetched[popLevel] = leaderboardText
		}(popLevel)
	}

	waitGroup.Wait()

	if err := joinLeaderboardErrors(errs[1:]); err != nil {
		return nil, err
	}

	b.skillTestCacheMu.Lock()
	if b.leaderboardEpoch < epochSnapshot {
		b.leaderboardEpoch = epochSnapshot
	}
	b.skillTestCacheMu.Unlock()

	leaderboards := make(map[int]string, numSkillTestLevels)
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		if found[popLevel] {
			leaderboards[popLevel] = cachedTexts[popLevel]
		} else {
			leaderboards[popLevel] = fetched[popLevel]
		}
	}
	return leaderboards, nil
}

func (b *Bot) fetchLeaderboard(cached bool, popLevel int) (string, error) {
	return b.fetchLeaderboardContext(context.Background(), cached, popLevel)
}

func (b *Bot) fetchLeaderboardContext(ctx context.Context, cached bool, popLevel int) (string, error) {
	// check if a local copy of the leaderboard exists
	if cached {
		if cachedText, found := b.getLocalLeaderboard(popLevel); found {
			return cachedText, nil
		}
	}

	if b.client == nil {
		return "", errors.New("HTTP client is not initialized")
	}

	// construct pop URL
	popURL := b.leaderboardURLFor(popLevel)

	var lastErr error
	var lastStatus int
	var lastStatusText string
	var nextRetryAfter time.Duration
	retriedSession := false
	skipBackoff := false

	for attempt := 0; attempt <= maxLeaderboardRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("fetching pop URL %s: %w", popURL, err)
		}
		if attempt > 0 && !skipBackoff {
			delay := b.leaderboardRetryDelay(attempt, nextRetryAfter)
			log.Printf("retrying %s in %v (attempt %d/%d)", popURL, delay.Round(time.Millisecond), attempt, maxLeaderboardRetries)
			if err := b.sleepContext(ctx, delay); err != nil {
				return "", fmt.Errorf("fetching pop URL %s: %w", popURL, err)
			}
		}
		skipBackoff = false
		nextRetryAfter = 0

		epoch := b.sessionEpoch.Load()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, popURL, nil)
		if err != nil {
			return "", fmt.Errorf("creating request for pop URL %s: %w", popURL, err)
		}

		// GET pop URL
		response, err := b.client.Do(req)
		if err != nil {
			if response != nil && response.Body != nil {
				response.Body.Close()
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", fmt.Errorf("fetching pop URL %s: %w", popURL, ctxErr)
			}
			lastErr = err
			continue
		}

		if isSessionExpiredStatus(response.StatusCode) {
			drainBody(response.Body)
			response.Body.Close()
			sessErr := fmt.Errorf("%w: fetching pop URL %s returned status %d %s", errSessionExpired, popURL, response.StatusCode, response.Status)
			if !retriedSession && b.client.Jar != nil {
				retriedSession = true
				if refreshErr := b.refreshSession(ctx, epoch); refreshErr != nil {
					return "", fmt.Errorf("%w: %w", sessErr, refreshErr)
				}
				skipBackoff = true
				attempt--
				continue
			}
			return "", sessErr
		}

		if response.StatusCode != http.StatusOK {
			lastErr = nil
			lastStatus = response.StatusCode
			lastStatusText = response.Status
			now := b.currentTime()
			retryAfter := parseRetryAfter(response.Header.Get("Retry-After"), now)
			drainBody(response.Body)
			response.Body.Close()
			if !isRetryableStatus(response.StatusCode) {
				return "", fmt.Errorf("fetching pop URL %s returned status %d %s", popURL, lastStatus, lastStatusText)
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", fmt.Errorf("fetching pop URL %s: %w", popURL, ctxErr)
			}
			nextRetryAfter = retryAfter
			continue
		}

		if b.isLoginRedirect(response) {
			drainBody(response.Body)
			response.Body.Close()
			sessErr := fmt.Errorf("%w: fetching pop URL %s redirected to login page %s", errSessionExpired, popURL, response.Request.URL.Path)
			if !retriedSession && b.client.Jar != nil {
				retriedSession = true
				if refreshErr := b.refreshSession(ctx, epoch); refreshErr != nil {
					return "", fmt.Errorf("%w: %w", sessErr, refreshErr)
				}
				skipBackoff = true
				attempt--
				continue
			}
			return "", sessErr
		}

		// convert pop URL GET response body to text
		responseBody, readErr := readBodyLimited(response.Body, maxLeaderboardBodyBytes)
		response.Body.Close()
		if readErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", fmt.Errorf("reading pop URL %s response body: %w", popURL, ctxErr)
			}
			return "", fmt.Errorf("reading pop URL %s response body: %w", popURL, readErr)
		}
		if len(bytes.TrimSpace(responseBody)) == 0 {
			return "", fmt.Errorf("fetching pop URL %s returned empty body", popURL)
		}

		leaderboardText := string(responseBody)
		// cache current leaderboard text
		if cacheErr := b.addToSkillTestCache(popLevel, leaderboardText); cacheErr != nil {
			log.Printf("Warning: failed to cache leaderboard for pop %d: %v", popLevel, cacheErr)
		}

		return leaderboardText, nil
	}

	if lastErr != nil {
		return "", fmt.Errorf("fetching pop URL %s: %w", popURL, lastErr)
	}
	return "", fmt.Errorf("fetching pop URL %s returned status %d %s", popURL, lastStatus, lastStatusText)
}
