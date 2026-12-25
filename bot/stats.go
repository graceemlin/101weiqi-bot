package bot

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/bwmarrin/discordgo"
)

// LeaderboardURL is the 101weiqi skill test leaderboard URL prefix.
var LeaderboardURL string

// Statistic holds puzzle completion performance for a single level.
type Statistic struct {
	Correct     string
	Time        string
	Leaderboard bool
	Top100      string
}

type fullData struct {
	userStats          [23]Statistic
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

func sendFlagError(session *discordgo.Session, channelID, usage string, err error) {
	session.ChannelMessageSend(channelID, usage)
	var parseErr *flagParseError
	if errors.As(err, &parseErr) {
		if parseErr.invalid {
			session.ChannelMessageSend(channelID, "Valid flags only please.\n")
		}
		if parseErr.duplicate {
			session.ChannelMessageSend(channelID, "Duplicate flags are not allowed!\n")
		}
	}
}

func buildUserRegex(username string) (*regexp.Regexp, error) {
	regexUser := encodedUser(username)
	pattern := fmt.Sprintf(`"%s",\s*(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`, regexUser)
	return regexp.Compile(pattern)
}

func formatProfileStats(username string, popToCachedLeaderboardText map[int]string, truncateResults bool) (string, fullData, error) {
	const profileStatsBorder = "===================================================="

	var results strings.Builder
	results.WriteString(fmt.Sprintf("```diff\n%s\nSkill Test Results: %s\n%s\n", profileStatsBorder, username, profileStatsBorder))

	var userData fullData
	userData.hardestLevelPassed = "N/A"

	regexForUser, err := buildUserRegex(username)
	if err != nil {
		return "", fullData{}, fmt.Errorf("compiling user regex for %q: %w", username, err)
	}

	// fetch stats per level
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		// converts pop level to kyu/dan ranks
		level := popToLevel(popLevel)

		// fetch leaderboard text for current level
		leaderboardText := popToCachedLeaderboardText[popLevel]

		// populate Statistic struct for current user and level
		found := populateStatistic(&userData.userStats[popLevel], regexForUser, leaderboardText)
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
			results.WriteString(fmt.Sprintf("%-5s\t%-7s\t%-11s\t %16s\n", level+":", currentStatistic.Correct, currentStatistic.Time, currentStatistic.Top100))
		}
	}

	// add tracked stats to the result
	if !truncateResults {
		results.WriteString(profileStatsBorder)
		results.WriteString("\n")
	}

	results.WriteString(fmt.Sprintf("Highest Level Passed: %s\nPerfect Scores: %s\nLeaderboard Placements: %s\n%s\n```",
		userData.hardestLevelPassed, strconv.Itoa(userData.perfectScores), strconv.Itoa(userData.placements), profileStatsBorder))

	return results.String(), userData, nil
}

func formatComparisonStats(username1, username2 string, popToCachedLeaderboardText map[int]string, truncateResults bool) (string, fullData, fullData, error) {
	const compareBorder = "========================================================="

	var compareResults strings.Builder
	compareResults.WriteString(fmt.Sprintf("```diff\n%s\nSkill Test Comparison: %s vs %s\n%s\n", compareBorder, username1, username2, compareBorder))

	var user1Data fullData
	user1Data.hardestLevelPassed = "N/A"

	var user2Data fullData
	user2Data.hardestLevelPassed = "N/A"

	var wins, losses, ties, nocontest int

	regexForUser1, err := buildUserRegex(username1)
	if err != nil {
		return "", fullData{}, fullData{}, fmt.Errorf("compiling user regex for %q: %w", username1, err)
	}
	regexForUser2, err := buildUserRegex(username2)
	if err != nil {
		return "", fullData{}, fullData{}, fmt.Errorf("compiling user regex for %q: %w", username2, err)
	}

	// fetch stats per level
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		level := popToLevel(popLevel)
		leaderboardText := popToCachedLeaderboardText[popLevel]

		firstUserFound := populateStatistic(&user1Data.userStats[popLevel], regexForUser1, leaderboardText)
		secondUserFound := populateStatistic(&user2Data.userStats[popLevel], regexForUser2, leaderboardText)

		currentUser1Statistic := user1Data.userStats[popLevel]
		currentUser2Statistic := user2Data.userStats[popLevel]

		// generate diff prefix
		currentLevelComparison, err := compareStatistics(currentUser1Statistic, currentUser2Statistic)
		if err != nil {
			return "", fullData{}, fullData{}, fmt.Errorf("comparing stats for level %s: %w", level, err)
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
			compareResults.WriteString(fmt.Sprintf("%-4s%-5s%-7s%-4s%-11s| %-7s%-4s%-13s\n",
				currentLevelComparison, level+":", currentUser1Statistic.Correct, currentUser1Statistic.Time,
				leaderboardUser1, currentUser2Statistic.Correct, currentUser2Statistic.Time, leaderboardUser2))
		}
	}

	if !truncateResults {
		compareResults.WriteString(compareBorder)
		compareResults.WriteString("\n")
	}

	// construct footer for tracked stats, add dividing column, maintain alignment
	compareResults.WriteString(fmt.Sprintf("%-31s| Highest Level Passed: %s\n", "Highest Level Passed: "+user1Data.hardestLevelPassed, user2Data.hardestLevelPassed))
	compareResults.WriteString(fmt.Sprintf("%-31s| Perfect Scores: %s\n", "Perfect Scores: "+strconv.Itoa(user1Data.perfectScores), strconv.Itoa(user2Data.perfectScores)))
	compareResults.WriteString(fmt.Sprintf("%-31s| Global Leaderboards: %s\n", "Global Leaderboards: "+strconv.Itoa(user1Data.placements), strconv.Itoa(user2Data.placements)))

	// add comparison stats
	compareResults.WriteString(fmt.Sprintf("%s\n+ Wins: %s\n- Losses: %s\n! Ties: %s\n*** No Contest: %s\n```",
		compareBorder, strconv.Itoa(wins), strconv.Itoa(losses), strconv.Itoa(ties), strconv.Itoa(nocontest)))

	return compareResults.String(), user1Data, user2Data, nil
}

func getProfileStats(message *discordgo.MessageCreate, session *discordgo.Session) {
	parts := strings.Fields(message.Content)
	if len(parts) == 0 || parts[0] != "!profile" {
		return
	}

	const profileUsage = "Usage: !profile <101weiqi_username> <flag>"

	var flags commandFlags
	if len(parts) == 3 {
		var err error
		flags, err = parseCommandFlags(parts[2])
		if err != nil {
			sendFlagError(session, message.ChannelID, profileUsage, err)
			return
		}
	} else if len(parts) != 2 {
		session.ChannelMessageSend(message.ChannelID, profileUsage)
		return
	}

	// user from message
	username := parts[1]

	cached := false
	_, isCached := getUserIDFromFriendCache(username)
	if isCached {
		cached = true
	} else {
		// check if user profile exists
		profileValid, resolvedID := validProfile(message, session, username)
		if !profileValid {
			return
		}

		// friend user
		if err := friend(ActionAddFriend, username, resolvedID); err != nil {
			log.Printf("Error friending user %s: %v", username, err)
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Error adding %s to friends list. Please try again later.", username))
			return
		}

		// add user info to cache
		if err := addToFriendCache(username, resolvedID); err != nil {
			log.Printf("Warning: failed to save friend cache for %s: %v", username, err)
		}
	}

	// print loading message
	if flags.forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Results for %s.", username)
		session.ChannelMessageSend(message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Results for %s.", username)
		session.ChannelMessageSend(message.ChannelID, loadingMessage)
	}

	// load leaderboard information
	popToCachedLeaderboardText, err := concurrentLeaderboardRetrieval(cached)
	if err != nil {
		log.Printf("Error retrieving leaderboards for %s: %v", username, err)
		session.ChannelMessageSend(message.ChannelID, "Error fetching skill test leaderboards. Please try again later.")
		return
	}

	formatted, userData, err := formatProfileStats(username, popToCachedLeaderboardText, flags.truncateResults)
	if err != nil {
		log.Printf("Error formatting profile stats for %s: %v", username, err)
		session.ChannelMessageSend(message.ChannelID, "Error formatting skill test results.")
		return
	}

	// print result
	if _, err := session.ChannelMessageSend(message.ChannelID, formatted); err != nil {
		log.Println("Error printing results:", err)
		return
	}

	if flags.makeGraph {
		if err := createAndSendGraph(&userData.userStats, username, FillStandard, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %s: %v", username, err)
			session.ChannelMessageSend(message.ChannelID, "Error generating histogram.")
		}
	}
}

func getComparisonStats(message *discordgo.MessageCreate, session *discordgo.Session) {
	parts := strings.Fields(message.Content)
	if len(parts) == 0 || parts[0] != "!compare" {
		return
	}

	const compareUsage = "Usage: !compare <101weiqi_username> <101weiqi_username> <flag>"

	var flags commandFlags
	if len(parts) == 4 {
		var err error
		flags, err = parseCommandFlags(parts[3])
		if err != nil {
			sendFlagError(session, message.ChannelID, compareUsage, err)
			return
		}
	} else if len(parts) != 3 {
		session.ChannelMessageSend(message.ChannelID, compareUsage)
		return
	}

	username1 := parts[1]
	username2 := parts[2]

	_, user1IsCached := getUserIDFromFriendCache(username1)
	if !user1IsCached {
		// check if user profile exists
		user1Valid, resolvedID1 := validProfile(message, session, username1)
		if !user1Valid {
			session.ChannelMessageSend(message.ChannelID, "Please try again with two valid 101weiqi usernames")
			return
		}

		// friend user 1
		if err := friend(ActionAddFriend, username1, resolvedID1); err != nil {
			log.Printf("Error friending user %s: %v", username1, err)
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Error adding %s to friends list. Please try again later.", username1))
			return
		}
		// add user 1 info to cache
		if err := addToFriendCache(username1, resolvedID1); err != nil {
			log.Printf("Warning: failed to save friend cache for %s: %v", username1, err)
		}
	}

	_, user2IsCached := getUserIDFromFriendCache(username2)
	if !user2IsCached {
		user2Valid, resolvedID2 := validProfile(message, session, username2)
		if !user2Valid {
			session.ChannelMessageSend(message.ChannelID, "Please try again with two valid 101weiqi usernames")
			return
		}

		// friend user 2
		if err := friend(ActionAddFriend, username2, resolvedID2); err != nil {
			log.Printf("Error friending user %s: %v", username2, err)
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Error adding %s to friends list. Please try again later.", username2))
			return
		}
		// add user 2 info to cache
		if err := addToFriendCache(username2, resolvedID2); err != nil {
			log.Printf("Warning: failed to save friend cache for %s: %v", username2, err)
		}
	}

	// cached check is true if both user profiles were previously queried
	cached := user1IsCached && user2IsCached

	// send loading messages
	if flags.forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Comparison for %s vs %s.", username1, username2)
		session.ChannelMessageSend(message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Comparison for %s vs %s.", username1, username2)
		session.ChannelMessageSend(message.ChannelID, loadingMessage)
	}

	popToCachedLeaderboardText, err := concurrentLeaderboardRetrieval(cached)
	if err != nil {
		log.Printf("Error retrieving leaderboards for %s vs %s: %v", username1, username2, err)
		session.ChannelMessageSend(message.ChannelID, "Error fetching skill test leaderboards. Please try again later.")
		return
	}

	formatted, user1Data, user2Data, err := formatComparisonStats(username1, username2, popToCachedLeaderboardText, flags.truncateResults)
	if err != nil {
		log.Printf("Error formatting comparison stats for %s vs %s: %v", username1, username2, err)
		session.ChannelMessageSend(message.ChannelID, "Error formatting skill test comparison.")
		return
	}

	// print result
	if _, err := session.ChannelMessageSend(message.ChannelID, formatted); err != nil {
		log.Println("Error printing results:", err)
		return
	}

	if flags.makeGraph {
		if err := createAndSendGraph(&user1Data.userStats, username1, FillStandard, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %s: %v", username1, err)
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Error generating histogram for %s.", username1))
		}
		if err := createAndSendGraph(&user2Data.userStats, username2, FillStandard, message, session); err != nil {
			log.Printf("Error generating/sending histogram for %s: %v", username2, err)
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Error generating histogram for %s.", username2))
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

func lookupProfileUserID(username string) (string, error) {
	if client == nil {
		return "", errors.New("HTTP client is not initialized")
	}

	profileURL := profileURLFor(username)

	// GET profile
	response, err := client.Get(profileURL)
	if err != nil {
		return "", fmt.Errorf("fetching profile URL %s: %w", profileURL, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, response.Body)
		return "", fmt.Errorf("%w: %d %s", errProfileNotFound, response.StatusCode, response.Status)
	}

	// parse profile HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		return "", fmt.Errorf("parsing profile HTML: %w", err)
	}

	// extract the userid
	userID, found := htmlDocument.Find(".staruser").Attr("userid")
	if !found || userID == "" {
		return "", errProfileIDAbsent
	}

	return userID, nil
}

func validProfile(message *discordgo.MessageCreate, session *discordgo.Session, username string) (bool, string) {
	// disallow self-lookup
	if username == Username {
		session.ChannelMessageSend(message.ChannelID, "You can see your own stats at https://www.101weiqi.com/guan/")
		return false, ""
	}

	userID, err := lookupProfileUserID(username)
	if err != nil {
		log.Printf("Error validating profile for %s: %v", username, err)
		switch {
		case errors.Is(err, errProfileNotFound):
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("101weiqi profile for the user \"%s\" not found. Please check spelling/capitalization.", username))
		case errors.Is(err, errProfileIDAbsent):
			session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("Could not read profile ID for \"%s\".", username))
		default:
			session.ChannelMessageSend(message.ChannelID, "Error fetching profile.")
		}
		return false, ""
	}

	return true, userID
}

func popToLevel(popLevel int) string {
	if popLevel <= 15 {
		return strconv.Itoa(16-popLevel) + "K"
	}
	return strconv.Itoa(popLevel-15) + "D"
}

func populateStatistic(statistic *Statistic, regexForUser *regexp.Regexp, text string) bool {
	// finds user data for current level from input text
	match := regexForUser.FindStringSubmatch(text)

	// checks if user's name only appears on the friends tab
	matches := regexForUser.FindAllString(text, -1)

	// if user's name appears more than once, user is on the leaderboard for this level
	if len(matches) > 1 {
		statistic.Leaderboard = true
	}

	if match != nil {
		// if user is found, populate Statistic with base stats
		statistic.Correct = strings.Trim(match[6], ",")
		statistic.Time = strings.Trim(match[8], ",")
		return true
	}

	// no results found for current level, update results line
	statistic.Correct = "N/A"
	statistic.Time = "N/A"
	return false
}

func encodedUser(username string) string {
	var encoded strings.Builder
	for _, character := range username {
		if character > 127 {
			// double escape unicode conversion if outside of ASCII range
			fmt.Fprintf(&encoded, "\\\\u%04x", character)
		} else {
			// escape regex metacharacters for ASCII characters
			encoded.WriteString(regexp.QuoteMeta(string(character)))
		}
	}
	return encoded.String()
}
