package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/PuerkitoBio/goquery"
	"github.com/bwmarrin/discordgo"
)

// Statistic holds puzzle completion performance for a single level.
type Statistic struct {
	Correct     string
	Time        string
	Leaderboard bool
	Top100      string
}

type fullData struct {
	userStats          [numSkillTestLevels + 1]Statistic
	hardestLevelPassed string
	placements         int
	perfectScores      int
}

type commandFlags struct {
	forceInvalidation bool
	truncateResults   bool
	makeGraph         bool
}

type flagParseError struct {
	badPrefix bool
	invalid   bool
	duplicate bool
}

func (e *flagParseError) Error() string {
	switch {
	case e.badPrefix:
		return "flags must start with '-'"
	case e.invalid && e.duplicate:
		return "invalid and duplicate flags"
	case e.invalid:
		return "invalid flag"
	case e.duplicate:
		return "duplicate flag"
	default:
		return "invalid flags"
	}
}

var (
	errProfileNotFound = errors.New("profile not found")
	errProfileIDAbsent = errors.New("profile userid not found")
	errInvalidProfile  = errors.New("invalid profile")
	errFriendAction    = errors.New("friend action failed")
)

func parseCommandFlags(flag string) (commandFlags, error) {
	if len(flag) < 2 || flag[0] != '-' {
		return commandFlags{}, &flagParseError{badPrefix: true}
	}

	var parsed commandFlags
	flagUsed := make(map[rune]bool, len(flag))
	var parseErr flagParseError

	for _, ch := range flag[1:] {
		if flagUsed[ch] {
			parseErr.duplicate = true
			continue
		}
		flagUsed[ch] = true

		switch ch {
		case 'f':
			parsed.forceInvalidation = true
		case 't':
			parsed.truncateResults = true
		case 'g':
			parsed.makeGraph = true
		default:
			parseErr.invalid = true
		}
	}

	if parseErr.invalid || parseErr.duplicate {
		return commandFlags{}, &parseErr
	}

	return parsed, nil
}

func sendFlagError(session discordSender, channelID, usage string, err error) {
	parts := []string{usage}
	var parseErr *flagParseError
	if errors.As(err, &parseErr) {
		if parseErr.invalid {
			parts = append(parts, "Valid flags only please.")
		}
		if parseErr.duplicate {
			parts = append(parts, "Duplicate flags are not allowed!")
		}
	}
	_ = sendChannelMessage(session, channelID, strings.Join(parts, "\n"))
}

func parseProfileArgs(session discordSender, channelID string, parts []string) (string, commandFlags, bool) {
	const profileUsage = "Usage: !profile <101weiqi_username> [-ftg]"

	var flags commandFlags
	if len(parts) == 3 {
		var err error
		flags, err = parseCommandFlags(parts[2])
		if err != nil {
			sendFlagError(session, channelID, profileUsage, err)
			return "", commandFlags{}, false
		}
	} else if len(parts) != 2 {
		_ = sendChannelMessage(session, channelID, profileUsage)
		return "", commandFlags{}, false
	}

	username := parts[1]
	if err := validateUsername(username); err != nil {
		_ = sendChannelMessage(session, channelID, "Invalid 101weiqi username.")
		return "", commandFlags{}, false
	}
	return username, flags, true
}

func parseCompareArgs(session discordSender, channelID string, parts []string) (string, string, commandFlags, bool) {
	const compareUsage = "Usage: !compare <101weiqi_username> <101weiqi_username> [-ftg]"

	var flags commandFlags
	if len(parts) == 4 {
		var err error
		flags, err = parseCommandFlags(parts[3])
		if err != nil {
			sendFlagError(session, channelID, compareUsage, err)
			return "", "", commandFlags{}, false
		}
	} else if len(parts) != 3 {
		_ = sendChannelMessage(session, channelID, compareUsage)
		return "", "", commandFlags{}, false
	}

	username1, username2 := parts[1], parts[2]
	if err := validateUsername(username1); err != nil {
		_ = sendChannelMessage(session, channelID, "Invalid 101weiqi username.")
		return "", "", commandFlags{}, false
	}
	if err := validateUsername(username2); err != nil {
		_ = sendChannelMessage(session, channelID, "Invalid 101weiqi username.")
		return "", "", commandFlags{}, false
	}
	return username1, username2, flags, true
}

func formatProfileStats(username string, popToCachedLeaderboardText map[int]string, truncateResults bool) (string, fullData) {
	const profileStatsBorder = "===================================================="

	var results strings.Builder
	results.Grow(1536 + len(username))
	fmt.Fprintf(&results, "```diff\n%s\nSkill Test Results: %s\n%s\n", profileStatsBorder, username, profileStatsBorder)

	var userData fullData
	userData.hardestLevelPassed = "N/A"

	userNeedle := userStatNeedle(username)

	// fetch stats per level
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		// converts pop level to kyu/dan ranks
		level := popToLevel(popLevel)

		// fetch leaderboard text for current level
		leaderboardText := popToCachedLeaderboardText[popLevel]

		// populate Statistic struct for current user and level
		found := populateStatistic(&userData.userStats[popLevel], userNeedle, leaderboardText)
		currentStatistic := userData.userStats[popLevel]

		// update statistics and strings
		if found {
			currentStatistic.Correct += "/10"
			currentStatistic.Time += " seconds"
			userData.hardestLevelPassed = level

			// update perfect level count
			if currentStatistic.Correct == "10/10" {
				userData.perfectScores++
			}

			// update leaderboard placement count and leaderboard top 100 text
			if currentStatistic.Leaderboard {
				userData.placements++
				currentStatistic.Top100 = "(Global Top 100)"
			}
		}

		// new result line for each level
		if !truncateResults {
			fmt.Fprintf(&results, "%-5s\t%-7s\t%-11s\t %16s\n", level+":", currentStatistic.Correct, currentStatistic.Time, currentStatistic.Top100)
		}
	}

	// add tracked stats to the result
	if !truncateResults {
		results.WriteString(profileStatsBorder)
		results.WriteString("\n")
	}

	fmt.Fprintf(&results, "Highest Level Passed: %s\nPerfect Scores: %d\nLeaderboard Placements: %d\n%s\n```",
		userData.hardestLevelPassed, userData.perfectScores, userData.placements, profileStatsBorder)

	return results.String(), userData
}

func comparisonFillTypes(wins, losses int) (FillType, FillType) {
	if wins > losses {
		return FillWinner, FillLoser
	}
	if wins < losses {
		return FillLoser, FillWinner
	}
	return FillStandard, FillStandard
}

func formatComparisonStats(username1, username2 string, popToCachedLeaderboardText map[int]string, truncateResults bool) (string, fullData, fullData, int, int, error) {
	const compareBorder = "========================================================="

	var compareResults strings.Builder
	compareResults.Grow(2048 + len(username1) + len(username2))
	fmt.Fprintf(&compareResults, "```diff\n%s\nSkill Test Comparison: %s vs %s\n%s\n", compareBorder, username1, username2, compareBorder)

	var user1Data fullData
	user1Data.hardestLevelPassed = "N/A"

	var user2Data fullData
	user2Data.hardestLevelPassed = "N/A"

	var wins, losses, ties, nocontest int

	user1Needle, user2Needle := userStatNeedle(username1), userStatNeedle(username2)

	// fetch stats per level
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		level := popToLevel(popLevel)
		leaderboardText := popToCachedLeaderboardText[popLevel]

		firstUserFound := populateStatistic(&user1Data.userStats[popLevel], user1Needle, leaderboardText)
		secondUserFound := populateStatistic(&user2Data.userStats[popLevel], user2Needle, leaderboardText)

		currentUser1Statistic := user1Data.userStats[popLevel]
		currentUser2Statistic := user2Data.userStats[popLevel]

		// generate diff prefix
		currentLevelComparison, err := compareStatistics(currentUser1Statistic, currentUser2Statistic)
		if err != nil {
			return "", fullData{}, fullData{}, 0, 0, fmt.Errorf("comparing stats for level %s: %w", level, err)
		}

		// update comparison stats
		switch currentLevelComparison {
		case "+  ":
			wins++
		case "-  ":
			losses++
		case "***":
			nocontest++
		case "!  ":
			ties++
		}

		if firstUserFound {
			currentUser1Statistic.Correct += "/10"
			currentUser1Statistic.Time += "s"
			user1Data.hardestLevelPassed = level

			if currentUser1Statistic.Correct == "10/10" {
				user1Data.perfectScores++
			}

			if currentUser1Statistic.Leaderboard {
				user1Data.placements++
				currentUser1Statistic.Top100 = "(Global Top 100)"
			}
		}

		if secondUserFound {
			currentUser2Statistic.Correct += "/10"
			currentUser2Statistic.Time += "s"
			user2Data.hardestLevelPassed = level

			if currentUser2Statistic.Correct == "10/10" {
				user2Data.perfectScores++
			}

			if currentUser2Statistic.Leaderboard {
				user2Data.placements++
				currentUser2Statistic.Top100 = "(Global Top 100)"
			}
		}

		var leaderboardUser1, leaderboardUser2 string
		if currentUser1Statistic.Leaderboard {
			leaderboardUser1 = " (Top 100)"
		}
		if currentUser2Statistic.Leaderboard {
			leaderboardUser2 = " (Top 100)"
		}

		if !truncateResults {
			fmt.Fprintf(&compareResults, "%-4s%-5s%-7s%-4s%-11s| %-7s%-4s%-13s\n",
				currentLevelComparison, level+":", currentUser1Statistic.Correct, currentUser1Statistic.Time,
				leaderboardUser1, currentUser2Statistic.Correct, currentUser2Statistic.Time, leaderboardUser2)
		}
	}

	if !truncateResults {
		compareResults.WriteString(compareBorder)
		compareResults.WriteString("\n")
	}

	// construct footer for tracked stats, add dividing column, maintain alignment
	fmt.Fprintf(&compareResults, "%-31s| Highest Level Passed: %s\n", "Highest Level Passed: "+user1Data.hardestLevelPassed, user2Data.hardestLevelPassed)
	fmt.Fprintf(&compareResults, "%-31s| Perfect Scores: %d\n", "Perfect Scores: "+strconv.Itoa(user1Data.perfectScores), user2Data.perfectScores)
	fmt.Fprintf(&compareResults, "%-31s| Global Leaderboards: %d\n", "Global Leaderboards: "+strconv.Itoa(user1Data.placements), user2Data.placements)

	// add comparison stats
	fmt.Fprintf(&compareResults, "%s\n+ Wins: %d\n- Losses: %d\n! Ties: %d\n*** No Contest: %d\n```", compareBorder, wins, losses, ties, nocontest)

	return compareResults.String(), user1Data, user2Data, wins, losses, nil
}

func (b *Bot) addFriendRemote(ctx context.Context, username string) error {
	if _, isCached := b.getUserIDFromFriendCache(username); isCached {
		return nil
	}
	if !b.hasFollowQuota() {
		return errFollowLimitReached
	}

	for attempt := range 2 {
		epoch := b.sessionEpoch.Load()
		b.sessionRWMu.RLock()
		page, profileErr := b.fetchProfilePage(ctx, username)
		var friendErr error
		if profileErr == nil && page.userID != "" {
			if !b.tryReserveFollowQuota() {
				b.sessionRWMu.RUnlock()
				return errFollowLimitReached
			}
			friendErr = b.friendWithCSRF(ctx, ActionAddFriend, username, page.userID, page)
		}
		b.sessionRWMu.RUnlock()

		if attempt == 0 && b.client != nil && b.client.Jar != nil &&
			(errors.Is(profileErr, errSessionExpired) || errors.Is(friendErr, errSessionExpired)) {
			if refreshErr := b.refreshSession(ctx, epoch); refreshErr != nil {
				return fmt.Errorf("%w: %w", errSessionExpired, refreshErr)
			}
			continue
		}

		if profileErr == nil && page.userID == "" {
			profileErr = errProfileIDAbsent
		}
		if profileErr != nil {
			return fmt.Errorf("%w: %w", errInvalidProfile, profileErr)
		}
		if friendErr != nil {
			return fmt.Errorf("%w: %w", errFriendAction, friendErr)
		}
		if err := b.addToFriendCache(username, page.userID); err != nil {
			log.Printf("Warning: failed to save friend cache for %q: %v", username, err)
		}
		return nil
	}
	return errSessionExpired
}

// ensureUserFriended adds username to the friends list and cache if absent.
// It returns true when already cached, or errInvalidProfile if validation fails.
func (b *Bot) ensureUserFriended(ctx context.Context, message *discordgo.MessageCreate, session discordSender, username string) (bool, error) {
	if _, isCached := b.getUserIDFromFriendCache(username); isCached {
		return true, nil
	}
	// disallow self-lookup
	if username == b.cfg.Username {
		_ = sendChannelMessage(session, message.ChannelID, "You can see your own stats at https://www.101weiqi.com/guan/")
		return false, errInvalidProfile
	}

	_, err := b.friendFlight.Do(ctx, b.baseContext(), "friend:"+username, b.cfg.CommandTimeout, func(sharedCtx context.Context) (struct{}, error) {
		return struct{}{}, b.addFriendRemote(sharedCtx, username)
	})
	if err == nil {
		return false, nil
	}

	switch {
	case errors.Is(err, errFollowLimitReached):
		log.Printf("Follow quota reached while adding %q: %v", username, err)
		_ = sendChannelMessage(session, message.ChannelID, "Hourly limit for adding new 101weiqi users reached. Please try again later.")
	case errors.Is(err, errSessionExpired):
		log.Printf("Error refreshing 101weiqi session while adding %q: %v", username, err)
		_ = sendChannelMessage(session, message.ChannelID, "the cookies aren't cookie-ing, please fix me :(")
	case errors.Is(err, errInvalidProfile):
		b.reportProfileError(message, session, username, err)
	default:
		log.Printf("Error friending user %q: %v", username, err)
		_ = sendChannelMessage(session, message.ChannelID, fmt.Sprintf("Error adding %s to friends list. Please try again later.", username))
	}
	return false, err
}

func (b *Bot) runProfileStats(ctx context.Context, message *discordgo.MessageCreate, session discordSender, username string, flags commandFlags) {
	cached, err := b.ensureUserFriended(ctx, message, session, username)
	if err != nil {
		return
	}
	if cached && b.needsLeaderboardRefresh() {
		cached = false
	}

	// print loading message
	if flags.forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Results for %s.", username)
		_ = sendChannelMessage(session, message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Results for %s.", username)
		_ = sendChannelMessage(session, message.ChannelID, loadingMessage)
	}

	// load leaderboard information
	popToCachedLeaderboardText, err := b.concurrentLeaderboardRetrieval(ctx, cached)
	if err != nil {
		log.Printf("Error retrieving leaderboards for %q: %v", username, err)
		_ = sendChannelMessage(session, message.ChannelID, "Error fetching skill test leaderboards. Please try again later.")
		return
	}

	formatted, userData := formatProfileStats(username, popToCachedLeaderboardText, flags.truncateResults)

	// print result
	if err := sendChannelMessage(session, message.ChannelID, formatted); err != nil {
		return
	}

	if flags.makeGraph {
		if err := b.createAndSendGraph(&userData.userStats, username, FillStandard, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %q: %v", username, err)
			_ = sendChannelMessage(session, message.ChannelID, "Error generating histogram.")
		}
	}
}

func (b *Bot) runComparisonStats(ctx context.Context, message *discordgo.MessageCreate, session discordSender, username1, username2 string, flags commandFlags) {
	// cached check is true if both user profiles were previously queried
	cached := true
	for _, username := range [2]string{username1, username2} {
		wasCached, err := b.ensureUserFriended(ctx, message, session, username)
		if err != nil {
			if errors.Is(err, errInvalidProfile) {
				_ = sendChannelMessage(session, message.ChannelID, "Please try again with two valid 101weiqi usernames")
			}
			return
		}
		cached = cached && wasCached
	}
	if cached && b.needsLeaderboardRefresh() {
		cached = false
	}

	// send loading messages
	if flags.forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Comparison for %s vs %s.", username1, username2)
		_ = sendChannelMessage(session, message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Comparison for %s vs %s.", username1, username2)
		_ = sendChannelMessage(session, message.ChannelID, loadingMessage)
	}

	popToCachedLeaderboardText, err := b.concurrentLeaderboardRetrieval(ctx, cached)
	if err != nil {
		log.Printf("Error retrieving leaderboards for %q vs %q: %v", username1, username2, err)
		_ = sendChannelMessage(session, message.ChannelID, "Error fetching skill test leaderboards. Please try again later.")
		return
	}

	formatted, user1Data, user2Data, wins, losses, err := formatComparisonStats(username1, username2, popToCachedLeaderboardText, flags.truncateResults)
	if err != nil {
		log.Printf("Error formatting comparison stats for %q vs %q: %v", username1, username2, err)
		_ = sendChannelMessage(session, message.ChannelID, "Error formatting skill test comparison.")
		return
	}

	// print result
	if err := sendChannelMessage(session, message.ChannelID, formatted); err != nil {
		return
	}

	if flags.makeGraph {
		fill1, fill2 := comparisonFillTypes(wins, losses)
		if err := b.createAndSendGraph(&user1Data.userStats, username1, fill1, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %q: %v", username1, err)
			_ = sendChannelMessage(session, message.ChannelID, fmt.Sprintf("Error generating histogram for %s.", username1))
		}
		if err := b.createAndSendGraph(&user2Data.userStats, username2, fill2, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %q: %v", username2, err)
			_ = sendChannelMessage(session, message.ChannelID, fmt.Sprintf("Error generating histogram for %s.", username2))
		}
	}
}

func compareStatistics(stat1, stat2 Statistic) (string, error) {
	// non-numeric comparison handling
	if stat1.Correct == "N/A" && stat2.Correct == "N/A" {
		return "***", nil
	} else if stat1.Correct == "N/A" {
		return "-  ", nil
	} else if stat2.Correct == "N/A" {
		return "+  ", nil
	}

	// convert compared stats from strings to ints for numeric comparisons
	time1, timeErr1 := strconv.Atoi(stat1.Time)
	if timeErr1 != nil {
		return "", fmt.Errorf("parsing time %q: %w", stat1.Time, timeErr1)
	}

	time2, timeErr2 := strconv.Atoi(stat2.Time)
	if timeErr2 != nil {
		return "", fmt.Errorf("parsing time %q: %w", stat2.Time, timeErr2)
	}

	correct1, correctErr1 := strconv.Atoi(stat1.Correct)
	if correctErr1 != nil {
		return "", fmt.Errorf("parsing correct count %q: %w", stat1.Correct, correctErr1)
	}

	correct2, correctErr2 := strconv.Atoi(stat2.Correct)
	if correctErr2 != nil {
		return "", fmt.Errorf("parsing correct count %q: %w", stat2.Correct, correctErr2)
	}

	// compare first by correct count, then time if result is unclear
	if correct1 > correct2 {
		return "+  ", nil
	} else if correct1 < correct2 {
		return "-  ", nil
	}

	if time1 == time2 {
		return "!  ", nil
	} else if time1 < time2 {
		return "+  ", nil
	}
	return "-  ", nil
}

type profilePage struct {
	userID                 string
	csrfToken              string
	csrfMiddlewareToken    string
	hasCSRFMiddlewareToken bool
}

func (b *Bot) fetchProfilePage(ctx context.Context, username string) (profilePage, error) {
	if b.client == nil {
		return profilePage{}, errors.New("HTTP client is not initialized")
	}

	profileURL := b.profileURLFor(username)
	expectedURL, err := url.Parse(profileURL)
	if err != nil {
		return profilePage{}, fmt.Errorf("parsing profile URL %s: %w", profileURL, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, profileURL, nil)
	if err != nil {
		return profilePage{}, fmt.Errorf("creating profile request for %s: %w", profileURL, err)
	}

	// GET profile
	response, err := b.client.Do(req)
	if err != nil {
		if response != nil && response.Body != nil {
			response.Body.Close()
		}
		return profilePage{}, fmt.Errorf("fetching profile URL %s: %w", profileURL, err)
	}
	defer response.Body.Close()

	if isSessionExpiredStatus(response.StatusCode) {
		drainBody(response.Body)
		return profilePage{}, fmt.Errorf("%w: profile returned status %d %s", errSessionExpired, response.StatusCode, response.Status)
	}
	if response.StatusCode == http.StatusNotFound {
		drainBody(response.Body)
		return profilePage{}, fmt.Errorf("%w: %d %s", errProfileNotFound, response.StatusCode, response.Status)
	}
	if response.StatusCode != http.StatusOK {
		drainBody(response.Body)
		return profilePage{}, fmt.Errorf("fetching profile URL %s returned status %d %s", profileURL, response.StatusCode, response.Status)
	}
	if b.isLoginRedirect(response) {
		drainBody(response.Body)
		return profilePage{}, fmt.Errorf("%w: profile redirected to login page %s", errSessionExpired, response.Request.URL.Path)
	}
	if response.Request != nil && response.Request.URL != nil &&
		normalizeURLPath(response.Request.URL.Path) != normalizeURLPath(expectedURL.Path) {
		drainBody(response.Body)
		return profilePage{}, fmt.Errorf("%w: redirected to unexpected profile path %s", errProfileNotFound, response.Request.URL.Path)
	}

	body, err := readBodyLimited(response.Body, maxProfileBodyBytes)
	if err != nil {
		return profilePage{}, fmt.Errorf("reading profile HTML: %w", err)
	}

	// parse profile HTML
	htmlDocument, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return profilePage{}, fmt.Errorf("parsing profile HTML: %w", err)
	}

	page := profilePage{csrfToken: b.findCookieValue(response, "csrftoken")}
	if rawUserID, ok := htmlDocument.Find(".staruser").Attr("userid"); ok && isASCIIDigits(rawUserID) {
		page.userID = rawUserID
	}
	page.csrfMiddlewareToken, page.hasCSRFMiddlewareToken = htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	return page, nil
}

func (b *Bot) reportProfileError(message *discordgo.MessageCreate, session discordSender, username string, err error) {
	log.Printf("Error validating profile for %q: %v", username, err)
	switch {
	case errors.Is(err, errProfileNotFound):
		_ = sendChannelMessage(session, message.ChannelID, fmt.Sprintf("101weiqi profile for the user \"%s\" not found. Please check spelling/capitalization.", username))
	case errors.Is(err, errProfileIDAbsent):
		_ = sendChannelMessage(session, message.ChannelID, fmt.Sprintf("Could not read profile ID for \"%s\".", username))
	default:
		_ = sendChannelMessage(session, message.ChannelID, "Error fetching profile.")
	}
}

var popLevelLabels = [numSkillTestLevels]string{"15K", "14K", "13K", "12K", "11K", "10K", "9K", "8K", "7K", "6K", "5K", "4K", "3K", "2K", "1K", "1D", "2D", "3D", "4D", "5D", "6D", "7D"}

func popToLevel(popLevel int) string {
	if popLevel >= 1 && popLevel <= len(popLevelLabels) {
		return popLevelLabels[popLevel-1]
	}
	if popLevel <= 15 {
		return strconv.Itoa(16-popLevel) + "K"
	}
	return strconv.Itoa(popLevel-15) + "D"
}

func populateStatistic(statistic *Statistic, needle, text string) bool {
	if correct, elapsed, firstMatchEnd, ok := scanUserStatMatch(text, needle); ok {
		statistic.Correct = correct
		statistic.Time = elapsed
		// A second valid match means the user appears on both the global leaderboard and the friends tab.
		_, _, _, statistic.Leaderboard = scanUserStatMatch(text[firstMatchEnd:], needle)
		return true
	}

	// no results found for current level, update results line
	statistic.Correct = "N/A"
	statistic.Time = "N/A"
	statistic.Leaderboard = false
	return false
}

func isRE2Space(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\f' || ch == '\r'
}

func isNonNegativeIntToken(token string) bool {
	if !isASCIIDigits(token) {
		return false
	}
	val, err := strconv.Atoi(token)
	return err == nil && val >= 0
}

// scanUserStatMatch finds needle followed by eight RE2 whitespace-separated
// tokens whose 6th and 8th tokens parse as non-negative integers.
// Malformed matches are skipped while scanning forward.
func scanUserStatMatch(text, needle string) (correct, elapsed string, end int, ok bool) {
	if needle == "" {
		return "", "", 0, false
	}
	for offset := 0; offset < len(text); {
		rel := strings.Index(text[offset:], needle)
		if rel < 0 {
			return "", "", 0, false
		}
		idx := offset + rel
		var tokens [8]string
		pos := idx + len(needle)
		complete := true
		for tokenIdx := range tokens {
			for pos < len(text) && isRE2Space(text[pos]) {
				pos++
			}
			start := pos
			for pos < len(text) && !isRE2Space(text[pos]) {
				pos++
			}
			if pos == start {
				complete = false
				break
			}
			tokens[tokenIdx] = text[start:pos]
		}
		if !complete {
			return "", "", 0, false
		}
		c := strings.Trim(tokens[5], ",")
		t := strings.Trim(tokens[7], ",")
		if isNonNegativeIntToken(c) && isNonNegativeIntToken(t) {
			return c, t, pos, true
		}
		offset = idx + 1
	}
	return "", "", 0, false
}

func userStatNeedle(username string) string {
	var encoded strings.Builder
	encoded.Grow(len(username) + 3)
	encoded.WriteByte('"')
	for _, character := range username {
		switch {
		case character == '"':
			encoded.WriteString(`\"`)
		case character == '\\':
			encoded.WriteString(`\\`)
		case character > 0xFFFF:
			r1, r2 := utf16.EncodeRune(character)
			fmt.Fprintf(&encoded, `\u%04x\u%04x`, r1, r2)
		case character > 127:
			fmt.Fprintf(&encoded, `\u%04x`, character)
		default:
			encoded.WriteByte(byte(character))
		}
	}
	encoded.WriteString(`",`)
	return encoded.String()
}
