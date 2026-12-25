package bot

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPopToLevel(t *testing.T) {
	tests := []struct {
		pop  int
		want string
	}{
		{1, "15K"},
		{10, "6K"},
		{15, "1K"},
		{16, "1D"},
		{20, "5D"},
		{22, "7D"},
	}

	for _, tc := range tests {
		if got := popToLevel(tc.pop); got != tc.want {
			t.Errorf("popToLevel(%d) = %q, want %q", tc.pop, got, tc.want)
		}
	}
}

func TestEncodedUser(t *testing.T) {
	tests := []struct {
		username string
		want     string
	}{
		{"alice", "alice"},
		{"player_123", "player_123"},
		{"a.b[1]+(c)", `a\.b\[1\]\+\(c\)`},
		{"围棋", `\\u56f4\\u68cb`},
		{"go_围棋.1", `go_\\u56f4\\u68cb\.1`},
	}

	for _, tc := range tests {
		if got := encodedUser(tc.username); got != tc.want {
			t.Errorf("encodedUser(%q) = %q, want %q", tc.username, got, tc.want)
		}
	}
}

func TestBuildUserRegex_SpecialCharacters(t *testing.T) {
	re, err := buildUserRegex("a.b[1]")
	if err != nil {
		t.Fatalf("buildUserRegex failed: %v", err)
	}

	// Must match literal "a.b[1]" and must NOT treat '.' or '[1]' as regex syntax.
	literalLine := `"a.b[1]", 1 2 3 4 5 9, 7 42,`
	nonMatchingLine := `"aXb1", 1 2 3 4 5 9, 7 42,`

	var stat Statistic
	if !populateStatistic(&stat, re, literalLine) {
		t.Fatalf("expected literal username to match")
	}
	if stat.Correct != "9" || stat.Time != "42" {
		t.Errorf("got Correct=%q Time=%q, want 9 and 42", stat.Correct, stat.Time)
	}

	var stat2 Statistic
	if populateStatistic(&stat2, re, nonMatchingLine) {
		t.Errorf("expected regex-metacharacter non-match, but matched %+v", stat2)
	}
}

func TestPopulateStatistic(t *testing.T) {
	t.Run("not found", func(t *testing.T) {
		re, err := buildUserRegex("missing")
		if err != nil {
			t.Fatalf("buildUserRegex: %v", err)
		}
		var stat Statistic
		if populateStatistic(&stat, re, `"other", 1 2 3 4 5 8, 7 30,`) {
			t.Fatalf("expected false for missing user")
		}
		if stat.Correct != "N/A" || stat.Time != "N/A" || stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("friends tab only", func(t *testing.T) {
		re, err := buildUserRegex("alice")
		if err != nil {
			t.Fatalf("buildUserRegex: %v", err)
		}
		var stat Statistic
		text := `"alice", a b c d e 8, g 55,`
		if !populateStatistic(&stat, re, text) {
			t.Fatalf("expected true for matching user")
		}
		if stat.Correct != "8" || stat.Time != "55" || stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("global top 100 and friends tab", func(t *testing.T) {
		re, err := buildUserRegex("bob")
		if err != nil {
			t.Fatalf("buildUserRegex: %v", err)
		}
		var stat Statistic
		text := `"bob", a b c d e 10, g 23, ... "bob", a b c d e 10, g 23,`
		if !populateStatistic(&stat, re, text) {
			t.Fatalf("expected true for matching user")
		}
		if stat.Correct != "10" || stat.Time != "23" || !stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("unicode username", func(t *testing.T) {
		re, err := buildUserRegex("围棋")
		if err != nil {
			t.Fatalf("buildUserRegex: %v", err)
		}
		var stat Statistic
		text := `"\u56f4\u68cb", a b c d e 9, g 31,`
		if !populateStatistic(&stat, re, text) {
			t.Fatalf("expected true for unicode username")
		}
		if stat.Correct != "9" || stat.Time != "31" {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})
}

func TestCompareStatistics(t *testing.T) {
	tests := []struct {
		name    string
		s1      Statistic
		s2      Statistic
		want    string
		wantErr bool
	}{
		{"both NA", Statistic{Correct: "N/A", Time: "N/A"}, Statistic{Correct: "N/A", Time: "N/A"}, "***", false},
		{"first NA", Statistic{Correct: "N/A", Time: "N/A"}, Statistic{Correct: "8", Time: "40"}, "-  ", false},
		{"second NA", Statistic{Correct: "8", Time: "40"}, Statistic{Correct: "N/A", Time: "N/A"}, "+  ", false},
		{"higher correct wins", Statistic{Correct: "10", Time: "90"}, Statistic{Correct: "9", Time: "10"}, "+  ", false},
		{"lower correct loses", Statistic{Correct: "7", Time: "10"}, Statistic{Correct: "8", Time: "90"}, "-  ", false},
		{"faster time breaks tie", Statistic{Correct: "9", Time: "25"}, Statistic{Correct: "9", Time: "40"}, "+  ", false},
		{"slower time breaks tie", Statistic{Correct: "9", Time: "45"}, Statistic{Correct: "9", Time: "30"}, "-  ", false},
		{"exact tie", Statistic{Correct: "10", Time: "30"}, Statistic{Correct: "10", Time: "30"}, "!  ", false},
		{"invalid time1 returns error", Statistic{Correct: "10", Time: "bad"}, Statistic{Correct: "10", Time: "30"}, "", true},
		{"invalid time2 returns error", Statistic{Correct: "10", Time: "30"}, Statistic{Correct: "10", Time: "bad"}, "", true},
		{"invalid correct1 returns error", Statistic{Correct: "bad", Time: "30"}, Statistic{Correct: "10", Time: "30"}, "", true},
		{"invalid correct2 returns error", Statistic{Correct: "10", Time: "30"}, Statistic{Correct: "bad", Time: "30"}, "", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compareStatistics(tc.s1, tc.s2)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (result %q)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("compareStatistics() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseCommandFlags(t *testing.T) {
	validTests := []struct {
		flag string
		want commandFlags
	}{
		{"-f", commandFlags{forceInvalidation: true}},
		{"-t", commandFlags{truncateResults: true}},
		{"-g", commandFlags{makeGraph: true}},
		{"-ft", commandFlags{forceInvalidation: true, truncateResults: true}},
		{"-gtf", commandFlags{forceInvalidation: true, truncateResults: true, makeGraph: true}},
	}

	for _, tc := range validTests {
		t.Run("valid_"+tc.flag, func(t *testing.T) {
			got, err := parseCommandFlags(tc.flag)
			if err != nil {
				t.Fatalf("parseCommandFlags(%q) returned unexpected error: %v", tc.flag, err)
			}
			if got != tc.want {
				t.Errorf("parseCommandFlags(%q) = %+v, want %+v", tc.flag, got, tc.want)
			}
		})
	}

	invalidTests := []struct {
		name          string
		flag          string
		wantBadPrefix bool
		wantInvalid   bool
		wantDuplicate bool
	}{
		{"empty", "", true, false, false},
		{"bare dash", "-", true, false, false},
		{"missing dash", "ft", true, false, false},
		{"invalid char", "-x", false, true, false},
		{"duplicate char", "-ff", false, false, true},
		{"double dash", "--f", false, true, false},
		{"both invalid and duplicate", "-ffx", false, true, true},
	}

	for _, tc := range invalidTests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCommandFlags(tc.flag)
			if err == nil {
				t.Fatalf("parseCommandFlags(%q) expected error, got nil", tc.flag)
			}
			var parseErr *flagParseError
			if !errors.As(err, &parseErr) {
				t.Fatalf("expected *flagParseError, got %T", err)
			}
			if parseErr.badPrefix != tc.wantBadPrefix || parseErr.invalid != tc.wantInvalid || parseErr.duplicate != tc.wantDuplicate {
				t.Errorf("flagParseError = %+v, want badPrefix=%v invalid=%v duplicate=%v",
					parseErr, tc.wantBadPrefix, tc.wantInvalid, tc.wantDuplicate)
			}
		})
	}
}

func TestFormatProfileStats(t *testing.T) {
	leaderboards := make(map[int]string, numSkillTestLevels)
	// Level 1 (15K): perfect + global top 100
	leaderboards[1] = `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20,`
	// Level 16 (1D): 8/10 friends only
	leaderboards[16] = `"alice", a b c d e 8, g 75,`

	full, data, err := formatProfileStats("alice", leaderboards, false)
	if err != nil {
		t.Fatalf("formatProfileStats full: %v", err)
	}
	if data.hardestLevelPassed != "1D" {
		t.Errorf("hardestLevelPassed = %q, want 1D", data.hardestLevelPassed)
	}
	if data.perfectScores != 1 {
		t.Errorf("perfectScores = %d, want 1", data.perfectScores)
	}
	if data.placements != 1 {
		t.Errorf("placements = %d, want 1", data.placements)
	}
	for _, wantSubstr := range []string{
		"Skill Test Results: alice",
		"15K:",
		"10/10",
		"20 seconds",
		"(Global Top 100)",
		"1D:",
		"8/10",
		"75 seconds",
		"Highest Level Passed: 1D",
		"Perfect Scores: 1",
		"Leaderboard Placements: 1",
	} {
		if !strings.Contains(full, wantSubstr) {
			t.Errorf("full output missing %q:\n%s", wantSubstr, full)
		}
	}

	truncated, _, err := formatProfileStats("alice", leaderboards, true)
	if err != nil {
		t.Fatalf("formatProfileStats truncated: %v", err)
	}
	if strings.Contains(truncated, "15K:") {
		t.Errorf("truncated output should omit per-level rows:\n%s", truncated)
	}
	if !strings.Contains(truncated, "Highest Level Passed: 1D") {
		t.Errorf("truncated output missing summary:\n%s", truncated)
	}
}

func TestFormatComparisonStats(t *testing.T) {
	leaderboards := make(map[int]string, numSkillTestLevels)
	// Level 1 (15K): alice 10/10 20s (top 100) vs bob 9/10 15s -> alice win (+)
	leaderboards[1] = `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20, "bob", a b c d e 9, g 15,`
	// Level 2 (14K): alice 9/10 30s vs bob 9/10 30s -> tie (!)
	leaderboards[2] = `"alice", a b c d e 9, g 30, "bob", a b c d e 9, g 30,`
	// Level 3 (13K): only bob -> loss (-)
	leaderboards[3] = `"bob", a b c d e 10, g 40,`
	// Levels 4..22: neither -> 19 no contest (***)

	out, u1, u2, err := formatComparisonStats("alice", "bob", leaderboards, false)
	if err != nil {
		t.Fatalf("formatComparisonStats: %v", err)
	}
	if u1.hardestLevelPassed != "14K" || u2.hardestLevelPassed != "13K" {
		t.Errorf("hardest levels = (%q, %q), want (14K, 13K)", u1.hardestLevelPassed, u2.hardestLevelPassed)
	}
	if u1.perfectScores != 1 || u2.perfectScores != 1 {
		t.Errorf("perfectScores = (%d, %d), want (1, 1)", u1.perfectScores, u2.perfectScores)
	}
	if u1.placements != 1 || u2.placements != 0 {
		t.Errorf("placements = (%d, %d), want (1, 0)", u1.placements, u2.placements)
	}
	for _, wantSubstr := range []string{
		"Skill Test Comparison: alice vs bob",
		"(Top 100)",
		"+ Wins: 1",
		"- Losses: 1",
		"! Ties: 1",
		"*** No Contest: 19",
	} {
		if !strings.Contains(out, wantSubstr) {
			t.Errorf("comparison output missing %q:\n%s", wantSubstr, out)
		}
	}
}

func TestFormatComparisonStats_InvalidNumericReturnsError(t *testing.T) {
	leaderboards := map[int]string{
		1: `"alice", a b c d e NOTANUM, g 20, "bob", a b c d e 9, g 15,`,
	}
	_, _, _, err := formatComparisonStats("alice", "bob", leaderboards, false)
	if err == nil {
		t.Fatalf("expected error for non-numeric stat, got nil")
	}
}

func TestLookupProfileUserID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/u/alice/":
			fmt.Fprint(w, `<html><body><span class="staruser" userid="54321"></span></body></html>`)
		case "/u/noid/":
			fmt.Fprint(w, `<html><body><p>no staruser element</p></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origClient := client
	origProfileURL := ProfileURL
	t.Cleanup(func() {
		client = origClient
		ProfileURL = origProfileURL
	})

	client = srv.Client()
	ProfileURL = srv.URL + "/u/"

	userID, err := lookupProfileUserID("alice")
	if err != nil {
		t.Fatalf("lookupProfileUserID(alice): %v", err)
	}
	if userID != "54321" {
		t.Errorf("userID = %q, want 54321", userID)
	}

	if _, err := lookupProfileUserID("missing"); !errors.Is(err, errProfileNotFound) {
		t.Errorf("lookupProfileUserID(missing) err = %v, want errProfileNotFound", err)
	}

	if _, err := lookupProfileUserID("noid"); !errors.Is(err, errProfileIDAbsent) {
		t.Errorf("lookupProfileUserID(noid) err = %v, want errProfileIDAbsent", err)
	}
}
