package bot

import (
	"fmt"
	"log"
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

func getProfileStats(message *discordgo.MessageCreate, session *discordgo.Session) {
	if !strings.HasPrefix(message.Content, "!profile") {
		return
	}

	// split into command and username
	parts := strings.Split(message.Content, " ")

	// handle cache invalidation, truncate, and graph flags
	forceInvalidation := false
	truncateResults := false
	makeGraph := false

	if len(parts) == 3 {
		flag := parts[2]
		if flag[0] != '-' {
			session.ChannelMessageSend(message.ChannelID, "Usage: !profile <101weiqi_username> <flag>")
			return
		}

		// create flag map for duplicate checks
		flagUsed := make(map[string]bool)
		dupeError := false
		invalidError := false

		for flagIndex := 0; flagIndex < len(flag); flagIndex++ {
			flagChar := string(flag[flagIndex])
			if flagUsed[flagChar] {
				dupeError = true
				break
			}

			flagUsed[flagChar] = true
			if flagChar == "f" {
				forceInvalidation = true
			} else if flagChar == "t" {
				truncateResults = true
			} else if flagChar == "g" {
				makeGraph = true
			} else if flagChar != "-" {
				invalidError = true
			}
		}

		if invalidError || dupeError {
			session.ChannelMessageSend(message.ChannelID, "Usage: !profile <101weiqi_username> <flag>\n")

			if invalidError {
				session.ChannelMessageSend(message.ChannelID, "Valid flags only please.\n")
			}

			if dupeError {
				session.ChannelMessageSend(message.ChannelID, "Duplicate flags are not allowed!\n")
			}

			return
		}
	} else if len(parts) != 2 {
		session.ChannelMessageSend(message.ChannelID, "Usage: !profile <101weiqi_username> <flag>")
		return
	}

	// user from message
	username := parts[1]

	var userID string
	cached := false
	cachedID, isCached := getUserIDFromFriendCache(username)
	if isCached {
		// if id is cached, set user_id to cached_id
		userID = cachedID

		// set cached check to true
		cached = true
	} else {
		// check if user profile exists
		profileValid, resolvedID := validProfile(message, session, username)
		if !profileValid {
			return
		}

		// set user_id to fetched id
		userID = resolvedID

		// friend user
		friend(ActionAddFriend, username, resolvedID, message, session)

		// add user info to cache
		addToFriendCache(username, userID)
	}

	// print loading message
	if forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Results for %s.", username)
		session.ChannelMessageSend(message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Results for %s.", username)
		session.ChannelMessageSend(message.ChannelID, loadingMessage)
	}

	// set border string
	profileStatsBorder := "===================================================="

	// start the results code block
	var results strings.Builder
	results.WriteString(fmt.Sprintf("```diff\n%s\nSkill Test Results: %s\n%s\n", profileStatsBorder, username, profileStatsBorder))

	// initialize full data
	var userData fullData
	userData.hardestLevelPassed = "N/A"

	// load leaderboard information
	popToCachedLeaderboardText := concurrentLeaderboardRetrieval(cached)

	// if username contains characters outside of the standard ASCII range, adjust regex query
	regexUser := encodedUser(username)
	regexForUser := regexp.MustCompile(fmt.Sprintf(`"%s",\s*(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`, regexUser))

	// fetch stats per level
	for popLevel := 1; popLevel <= 22; popLevel++ {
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

		var currentLine strings.Builder
		// add statistics to current line
		currentLine.WriteString(fmt.Sprintf("%-5s\t%-7s\t%-11s\t %16s\n", level+":", currentStatistic.Correct, currentStatistic.Time, currentStatistic.Top100))

		// new result line for each level
		if !truncateResults {
			results.WriteString(currentLine.String())
		}
	}

	// add tracked stats to the result
	if !truncateResults {
		results.WriteString(profileStatsBorder)
		results.WriteString("\n")
	}

	results.WriteString(fmt.Sprintf("Highest Level Passed: %s\nPerfect Scores: %s\nLeaderboard Placements: %s\n%s\n```",
		userData.hardestLevelPassed, strconv.Itoa(userData.perfectScores), strconv.Itoa(userData.placements), profileStatsBorder))

	// print result
	_, printResultError := session.ChannelMessageSend(message.ChannelID, results.String())
	if printResultError != nil {
		log.Fatal("Error printing results:", printResultError)
	}

	if makeGraph {
		graphCreate(&userData.userStats, username, FillStandard)
		graphPrint(username, message, session)
	}
}

func getComparisonStats(message *discordgo.MessageCreate, session *discordgo.Session) {
	if !strings.HasPrefix(message.Content, "!compare") {
		return
	}

	// split into command and usernames
	parts := strings.Split(message.Content, " ")

	// handle cache invalidation, truncate, and graph flags
	makeGraph := false
	truncateResults := false
	forceInvalidation := false

	if len(parts) == 4 {
		flag := parts[3]
		if flag[0] != '-' {
			session.ChannelMessageSend(message.ChannelID, "Usage: !compare <101weiqi_username> <flag>")
			return
		}

		// create flag map for duplicate checks
		flagUsed := make(map[string]bool)
		dupeError := false
		invalidError := false

		for flagIndex := 0; flagIndex < len(flag); flagIndex++ {
			flagChar := string(flag[flagIndex])
			if flagUsed[flagChar] {
				dupeError = true
				break
			}

			flagUsed[flagChar] = true
			if flagChar == "f" {
				forceInvalidation = true
			} else if flagChar == "t" {
				truncateResults = true
			} else if flagChar == "g" {
				makeGraph = true
			} else if flagChar != "-" {
				invalidError = true
			}
		}

		if invalidError || dupeError {
			session.ChannelMessageSend(message.ChannelID, "Usage: !compare <101weiqi_username> <101weiqi_username> <flag>")

			if invalidError {
				session.ChannelMessageSend(message.ChannelID, "Valid flags only please.\n")
			}

			if dupeError {
				session.ChannelMessageSend(message.ChannelID, "Duplicate flags are not allowed!\n")
			}

			return
		}
	} else if len(parts) != 3 {
		session.ChannelMessageSend(message.ChannelID, "Usage: !compare <101weiqi_username> <101weiqi_username> <flag>")
		return
	}

	username1 := parts[1]
	username2 := parts[2]

	var user1ID string
	var user2ID string

	cachedID1, user1IsCached := getUserIDFromFriendCache(username1)
	if user1IsCached {
		// if id is cached, set user_id1 to cached_id1
		user1ID = cachedID1
	} else {
		// check if user profiles exist
		user1Valid, resolvedID1 := validProfile(message, session, username1)
		if !user1Valid {
			session.ChannelMessageSend(message.ChannelID, "Please try again with two valid 101weiqi usernames")
			return
		}

		// update user 1 id
		user1ID = resolvedID1
		// friend user 1
		friend(ActionAddFriend, username1, user1ID, message, session)
		// add user 1 info to cache
		addToFriendCache(username1, user1ID)
	}

	cachedID2, user2IsCached := getUserIDFromFriendCache(username2)
	if user2IsCached {
		// if id is cached, set user2_id to cached_id2
		user2ID = cachedID2
	} else {
		user2Valid, resolvedID2 := validProfile(message, session, username2)
		if !user2Valid {
			session.ChannelMessageSend(message.ChannelID, "Please try again with two valid 101weiqi usernames")
			return
		}

		// update user 2 id
		user2ID = resolvedID2
		// friend user 2
		friend(ActionAddFriend, username2, user2ID, message, session)
		// add user 2 info to cache
		addToFriendCache(username2, user2ID)
	}

	// cached check is true if both user profiles were previously queried
	cached := user1IsCached && user2IsCached

	// send loading messages
	if forceInvalidation {
		invalidationMessage := fmt.Sprintf("Fetching updated Skill Test Comparison for %s vs %s.", username1, username2)
		session.ChannelMessageSend(message.ChannelID, invalidationMessage)
		cached = false
	} else if !cached {
		loadingMessage := fmt.Sprintf("Fetching Skill Test Comparison for %s vs %s.", username1, username2)
		session.ChannelMessageSend(message.ChannelID, loadingMessage)
	}

	// set border string
	compareBorder := "========================================================="

	// start the results code block
	var compareResults strings.Builder
	compareResults.WriteString(fmt.Sprintf("```diff\n%s\nSkill Test Comparison: %s vs %s\n%s\n", compareBorder, username1, username2, compareBorder))

	// initialize full data
	var user1Data fullData
	user1Data.hardestLevelPassed = "N/A"

	var user2Data fullData
	user2Data.hardestLevelPassed = "N/A"

	// initialize comparison stats
	var wins, losses, ties, nocontest int

	popToCachedLeaderboardText := concurrentLeaderboardRetrieval(cached)

	// if username contains characters outside of the standard ASCII range, adjust regex query
	regexUser1 := encodedUser(username1)
	regexUser2 := encodedUser(username2)
	regexForUser1 := regexp.MustCompile(fmt.Sprintf(`"%s",\s*(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`, regexUser1))
	regexForUser2 := regexp.MustCompile(fmt.Sprintf(`"%s",\s*(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`, regexUser2))

	// fetch stats per level
	for popLevel := 1; popLevel <= 22; popLevel++ {
		var currentLine strings.Builder
		// converts pop level to kyu/dan ranks
		level := popToLevel(popLevel)
		// fetch leaderboard text
		leaderboardText := popToCachedLeaderboardText[popLevel]

		// populate Statistic struct for user 1
		firstUserFound := populateStatistic(&user1Data.userStats[popLevel], regexForUser1, leaderboardText)
		// populate Statistic struct for user 2
		secondUserFound := populateStatistic(&user2Data.userStats[popLevel], regexForUser2, leaderboardText)

		currentUser1Statistic := user1Data.userStats[popLevel]
		currentUser2Statistic := user2Data.userStats[popLevel]

		// generate diff prefix
		currentLevelComparison := compareStatistics(currentUser1Statistic, currentUser2Statistic)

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
			// update strings and hardest level passed for user 1
			currentUser1Statistic.Correct += "/10"
			currentUser1Statistic.Time += "s"
			user1Data.hardestLevelPassed = level

			// update user 1 perfect level count for user 1
			if currentUser1Statistic.Correct == "10/10" {
				user1Data.perfectScores++
			}

			// update leaderboard placement count and leaderboard top 100 text for user 1
			if currentUser1Statistic.Leaderboard {
				user1Data.placements++
				currentUser1Statistic.Top100 = "(Global Top 100)"
			}
		}

		if secondUserFound {
			// update strings and hardest level passed for user 2
			currentUser2Statistic.Correct += "/10"
			currentUser2Statistic.Time += "s"
			user2Data.hardestLevelPassed = level

			// update user 2 perfect level count
			if currentUser2Statistic.Correct == "10/10" {
				user2Data.perfectScores++
			}

			// update leaderboard placement count and leaderboard top 100 text for user 2
			if currentUser2Statistic.Leaderboard {
				user2Data.placements++
				currentUser2Statistic.Top100 = "(Global Top 100)"
			}
		}

		var leaderboardUser1 strings.Builder
		var leaderboardUser2 strings.Builder

		if currentUser1Statistic.Leaderboard {
			leaderboardUser1.WriteString(" (Top 100)")
		}
		if currentUser2Statistic.Leaderboard {
			leaderboardUser2.WriteString(" (Top 100)")
		}

		currentLine.WriteString(fmt.Sprintf("%-4s%-5s%-7s%-4s%-11s| %-7s%-4s%-13s\n",
			currentLevelComparison, level+":", currentUser1Statistic.Correct, currentUser1Statistic.Time,
			leaderboardUser1.String(), currentUser2Statistic.Correct, currentUser2Statistic.Time, leaderboardUser2.String()))

		if !truncateResults {
			// add current line to result
			compareResults.WriteString(currentLine.String())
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
	comparisonStats := fmt.Sprintf("%s\n+ Wins: %s\n- Losses: %s\n! Ties: %s\n*** No Contest: %s\n```",
		compareBorder, strconv.Itoa(wins), strconv.Itoa(losses), strconv.Itoa(ties), strconv.Itoa(nocontest))
	// append to compare_results
	compareResults.WriteString(comparisonStats)

	// print result
	_, printResultError := session.ChannelMessageSend(message.ChannelID, compareResults.String())
	if printResultError != nil {
		log.Fatal("Error printing results:", printResultError)
	}

	if makeGraph {
		graphCreate(&user1Data.userStats, username1, FillStandard)
		graphPrint(username1, message, session)

		graphCreate(&user2Data.userStats, username2, FillStandard)
		graphPrint(username2, message, session)
	}
}

func compareStatistics(stat1, stat2 Statistic) string {
	// non-numeric comparison handling
	if stat1.Correct == "N/A" && stat2.Correct == "N/A" {
		return "***"
	} else if stat1.Correct == "N/A" {
		return "-  "
	} else if stat2.Correct == "N/A" {
		return "+  "
	}

	// convert compared stats from strings to ints for numeric comparisons
	time1, timeErr1 := strconv.Atoi(stat1.Time)
	if timeErr1 != nil {
		log.Fatal("Error: the math isn't mathing", timeErr1)
	}

	time2, timeErr2 := strconv.Atoi(stat2.Time)
	if timeErr2 != nil {
		log.Fatal("Error: the math isn't mathing", timeErr2)
	}

	correct1, correctErr1 := strconv.Atoi(stat1.Correct)
	if correctErr1 != nil {
		log.Fatal("Error: the math isn't mathing", correctErr1)
	}

	correct2, correctErr2 := strconv.Atoi(stat2.Correct)
	if correctErr2 != nil {
		log.Fatal("Error: the math isn't mathing", correctErr2)
	}

	// compare first by correct count, then time if result is unclear
	if correct1 > correct2 {
		return "+  "
	} else if correct1 < correct2 {
		return "-  "
	} else {
		if time1 == time2 {
			return "!  "
		} else if time1 < time2 {
			return "+  "
		} else {
			return "-  "
		}
	}
}

func validProfile(message *discordgo.MessageCreate, session *discordgo.Session, username string) (bool, string) {
	// construct the profile URL
	profileURL := fmt.Sprintf("https://www.101weiqi.com/u/%s/", username)

	// disallow self-lookup
	if username == Username {
		session.ChannelMessageSend(message.ChannelID, "You can see your own stats at https://www.101weiqi.com/guan/")
		return false, ""
	}

	// GET profile
	response, err := client.Get(profileURL)
	if err != nil {
		log.Println("Error fetching URL:", err)
		session.ChannelMessageSend(message.ChannelID, "Error fetching profile.")
		return false, ""
	}
	defer response.Body.Close()

	if response.StatusCode != 200 {
		log.Printf("Status code error: %d %s", response.StatusCode, response.Status)
		session.ChannelMessageSend(message.ChannelID, fmt.Sprintf("101weiqi profile for the user \"%s\" not found. Please check spelling/capitalization.", username))
		return false, ""
	}

	// parse profile HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		log.Fatal("Error parsing profile HTML:", err)
		return false, ""
	}

	// extract the userid
	userID, found := htmlDocument.Find(".staruser").Attr("userid")
	if !found {
		log.Fatal("Error finding profile ID:", err)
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
		// if user if found, populate Statistic with base stats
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
			// if in ASCII range, keep character the same
			encoded.WriteRune(character)
		}
	}
	return encoded.String()
}
