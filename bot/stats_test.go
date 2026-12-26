package bot

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestPopulateStatistic(t *testing.T) {
	t.Run("not found", func(t *testing.T) {
		needle := userStatNeedle("missing")
		stat := Statistic{Leaderboard: true}
		if populateStatistic(&stat, needle, `"other", 1 2 3 4 5 8, 7 30,`) {
			t.Fatalf("expected false for missing user")
		}
		if stat.Correct != "N/A" || stat.Time != "N/A" || stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("friends tab only", func(t *testing.T) {
		needle := userStatNeedle("alice")
		stat := Statistic{Leaderboard: true}
		if !populateStatistic(&stat, needle, `"alice", a b c d e 8, g 55,`) {
			t.Fatalf("expected true for matching user")
		}
		if stat.Correct != "8" || stat.Time != "55" || stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("global top 100 and friends tab", func(t *testing.T) {
		needle := userStatNeedle("bob")
		var stat Statistic
		text := `"bob", a b c d e 10, g 23, ... "bob", a b c d e 10, g 23,`
		if !populateStatistic(&stat, needle, text) {
			t.Fatalf("expected true for matching user")
		}
		if stat.Correct != "10" || stat.Time != "23" || !stat.Leaderboard {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("unicode username", func(t *testing.T) {
		needle := userStatNeedle("围棋")
		var stat Statistic
		if !populateStatistic(&stat, needle, `"\u56f4\u68cb", a b c d e 9, g 31,`) {
			t.Fatalf("expected true for unicode username")
		}
		if stat.Correct != "9" || stat.Time != "31" {
			t.Errorf("unexpected stat: %+v", stat)
		}
	})

	t.Run("regex metacharacters matched literally", func(t *testing.T) {
		needle := userStatNeedle("a.b[1]")

		var stat Statistic
		if !populateStatistic(&stat, needle, `"a.b[1]", 1 2 3 4 5 9, 7 42,`) {
			t.Fatalf("expected literal username to match")
		}
		if stat.Correct != "9" || stat.Time != "42" {
			t.Errorf("got Correct=%q Time=%q, want 9 and 42", stat.Correct, stat.Time)
		}

		var nonMatch Statistic
		if populateStatistic(&nonMatch, needle, `"aXb1", 1 2 3 4 5 9, 7 42,`) {
			t.Errorf("regex metacharacters should not match %q", "aXb1")
		}
	})

	t.Run("skips malformed non-numeric match and finds later valid entry", func(t *testing.T) {
		needle := userStatNeedle("alice")
		var stat Statistic
		text := `"alice", a b c d e BAD, g 20, noise "alice", a b c d e 9, g 34, "alice", a b c d e 9, g 34,`
		if !populateStatistic(&stat, needle, text) {
			t.Fatalf("expected valid second match to succeed")
		}
		if stat.Correct != "9" || stat.Time != "34" || !stat.Leaderboard {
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

func TestFormatProfileStats(t *testing.T) {
	leaderboards := map[int]string{
		// Level 1 (15K): perfect + global top 100
		1: `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20,`,
		// Level 16 (1D): 8/10 friends only
		16: `"alice", a b c d e 8, g 75,`,
	}

	full, data := formatProfileStats("alice", leaderboards, false)
	if data.hardestLevelPassed != "1D" || data.perfectScores != 1 || data.placements != 1 {
		t.Errorf("unexpected summary data: %+v", data)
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

	truncated, _ := formatProfileStats("alice", leaderboards, true)
	if strings.Contains(truncated, "15K:") {
		t.Errorf("truncated output should omit per-level rows:\n%s", truncated)
	}
	if !strings.Contains(truncated, "Highest Level Passed: 1D") {
		t.Errorf("truncated output missing summary:\n%s", truncated)
	}
}

func TestFormatComparisonStats(t *testing.T) {
	leaderboards := map[int]string{
		// Level 1 (15K): alice 10/10 20s (top 100) vs bob 9/10 15s -> win (+)
		1: `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20, "bob", a b c d e 9, g 15,`,
		// Level 2 (14K): alice 9/10 30s vs bob 9/10 30s -> tie (!)
		2: `"alice", a b c d e 9, g 30, "bob", a b c d e 9, g 30,`,
		// Level 3 (13K): only bob -> loss (-)
		3: `"bob", a b c d e 10, g 40,`,
		// Levels 4..22: neither -> 19 no contest (***)
	}

	res, err := formatComparisonStats("alice", "bob", leaderboards, false)
	if err != nil {
		t.Fatalf("formatComparisonStats: %v", err)
	}
	if res.wins != 1 || res.losses != 1 {
		t.Errorf("wins/losses = (%d, %d), want (1, 1)", res.wins, res.losses)
	}
	if res.user1.hardestLevelPassed != "14K" || res.user2.hardestLevelPassed != "13K" {
		t.Errorf("hardest levels = (%q, %q), want (14K, 13K)", res.user1.hardestLevelPassed, res.user2.hardestLevelPassed)
	}
	if res.user1.perfectScores != 1 || res.user2.perfectScores != 1 {
		t.Errorf("perfectScores = (%d, %d), want (1, 1)", res.user1.perfectScores, res.user2.perfectScores)
	}
	if res.user1.placements != 1 || res.user2.placements != 0 {
		t.Errorf("placements = (%d, %d), want (1, 0)", res.user1.placements, res.user2.placements)
	}
	for _, wantSubstr := range []string{
		"Skill Test Comparison: alice vs bob",
		"(Top 100)",
		"+ Wins: 1",
		"- Losses: 1",
		"! Ties: 1",
		"*** No Contest: 19",
	} {
		if !strings.Contains(res.formatted, wantSubstr) {
			t.Errorf("comparison output missing %q:\n%s", wantSubstr, res.formatted)
		}
	}
}

func TestComparisonFillTypes(t *testing.T) {
	if f1, f2 := comparisonFillTypes(5, 2); f1 != FillWinner || f2 != FillLoser {
		t.Errorf("comparisonFillTypes(5, 2) = (%v, %v), want (FillWinner, FillLoser)", f1, f2)
	}
	if f1, f2 := comparisonFillTypes(2, 5); f1 != FillLoser || f2 != FillWinner {
		t.Errorf("comparisonFillTypes(2, 5) = (%v, %v), want (FillLoser, FillWinner)", f1, f2)
	}
	if f1, f2 := comparisonFillTypes(3, 3); f1 != FillStandard || f2 != FillStandard {
		t.Errorf("comparisonFillTypes(3, 3) = (%v, %v), want (FillStandard, FillStandard)", f1, f2)
	}
}

func TestFormatComparisonStats_SkipsMalformedNonNumericEntries(t *testing.T) {
	leaderboards := map[int]string{
		1: `"alice", a b c d e NOTANUM, g 20, "bob", a b c d e 9, g 15,`,
	}
	res, err := formatComparisonStats("alice", "bob", leaderboards, false)
	if err != nil {
		t.Fatalf("formatComparisonStats unexpected error: %v", err)
	}
	if res.user1.userStats[1].Correct != "N/A" || res.user2.userStats[1].Correct != "9" || res.wins != 0 || res.losses != 1 {
		t.Errorf("got u1=%+v u2=%+v wins=%d losses=%d", res.user1.userStats[1], res.user2.userStats[1], res.wins, res.losses)
	}
}

func referenceEncodedUser(username string) string {
	var encoded strings.Builder
	for _, character := range username {
		switch {
		case character == '"':
			encoded.WriteString(regexp.QuoteMeta(`\"`))
		case character == '\\':
			encoded.WriteString(regexp.QuoteMeta(`\\`))
		case character > 0xFFFF:
			r1, r2 := utf16.EncodeRune(character)
			fmt.Fprintf(&encoded, `\\u%04x\\u%04x`, r1, r2)
		case character > 127:
			fmt.Fprintf(&encoded, `\\u%04x`, character)
		default:
			encoded.WriteString(regexp.QuoteMeta(string(character)))
		}
	}
	return encoded.String()
}

func referencePopulateStatistic(username, text string) (Statistic, bool) {
	pattern := fmt.Sprintf(`"%s",\s*(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`, referenceEncodedUser(username))
	re := regexp.MustCompile(pattern)

	var stat Statistic
	foundFirst := false
	for offset := 0; offset < len(text); {
		loc := re.FindStringSubmatchIndex(text[offset:])
		if loc == nil {
			break
		}
		idx := offset + loc[0]
		c := strings.Trim(text[offset+loc[12]:offset+loc[13]], ",")
		elapsed := strings.Trim(text[offset+loc[16]:offset+loc[17]], ",")
		if isNonNegativeIntToken(c) && isNonNegativeIntToken(elapsed) {
			if !foundFirst {
				stat.Correct = c
				stat.Time = elapsed
				foundFirst = true
				offset = offset + loc[1]
				continue
			}
			stat.Leaderboard = true
			break
		}
		offset = idx + 1
	}
	if foundFirst {
		return stat, true
	}
	stat.Correct = "N/A"
	stat.Time = "N/A"
	return stat, false
}

func TestPopulateStatisticDifferentialAgainstRE2(t *testing.T) {
	cases := []struct {
		name     string
		username string
		text     string
	}{
		// ASCII and whitespace coverage
		{
			name:     "ascii simple match",
			username: "alice",
			text:     `prefix "alice", t1 t2 t3 t4 t5 10, t7 45, suffix`,
		},
		{
			name:     "ascii zero space after needle",
			username: "alice",
			text:     `"alice",1 2 3 4 5 9, 7 33,`,
		},
		{
			name:     "all five RE2 ASCII whitespace bytes",
			username: "alice",
			text:     "\"alice\",\t\n\f\r 1\t2\n3\f4\r5 8,\r\n7\t\f29,",
		},
		{
			name:     "empty username",
			username: "",
			text:     `"", 1 2 3 4 5 7, 7 20, "", 1 2 3 4 5 6, 7 25,`,
		},
		{
			name:     "ascii boundary bytes NUL and DEL",
			username: "\x00a\x7f",
			text:     "\"\x00a\x7f\", 1 2 3 4 5 9, 7 18,",
		},
		{
			name:     "username with space quote comma backslash",
			username: "a b\"c,d\\e",
			text:     `"a b\"c,d\\e", 1 2 3 4 5 10, 7 12,`,
		},

		// Unicode BMP, >0xFFFF runes, and invalid UTF-8
		{
			name:     "unicode BMP escaped",
			username: "围棋",
			text:     `"\u56f4\u68cb", 1 2 3 4 5 9, 7 31,`,
		},
		{
			name:     "unicode BMP raw does not match",
			username: "围棋",
			text:     `"围棋", 1 2 3 4 5 9, 7 31,`,
		},
		{
			name:     "unicode 0x0080 boundary",
			username: "\u0080",
			text:     `"\u0080", 1 2 3 4 5 8, 7 40,`,
		},
		{
			name:     "supplementary plane emoji >0xFFFF uses UTF-16 surrogates",
			username: "go😀1",
			text:     `"go\ud83d\ude001", 1 2 3 4 5 10, 7 19,`,
		},
		{
			name:     "supplementary plane CJK >0xFFFF uses UTF-16 surrogates",
			username: "𠀀",
			text:     `"\ud840\udc00", 1 2 3 4 5 7, 7 50, "\ud840\udc00", 1 2 3 4 5 6, 7 60,`,
		},
		{
			name:     "invalid UTF-8 bytes in username decode to RuneError",
			username: "bad\xff\xfeuser",
			text:     `"bad\ufffd\ufffduser", 1 2 3 4 5 9, 7 27,`,
		},
		{
			name:     "invalid UTF-8 bytes inside text tokens",
			username: "alice",
			text:     "\"alice\", \xff 2 3 4 5 ,9\xfe, 7 ,42\x80,",
		},
		{
			name:     "invalid UTF-8 lead byte before ASCII space",
			username: "alice",
			text:     "\"alice\", \xc2 2 3 4 5 8, 7 30,",
		},

		// Regex metacharacters
		{
			name:     "metacharacters a.b[1] literal match",
			username: "a.b[1]",
			text:     `"a.b[1]", 1 2 3 4 5 9, 7 42,`,
		},
		{
			name:     "metacharacters a.b[1] does not match wildcard",
			username: "a.b[1]",
			text:     `"aXb1", 1 2 3 4 5 9, 7 42,`,
		},
		{
			name:     "all regex metacharacters",
			username: `a.b+c*d?e(f)g[h]i{j}k^l$m|n\o`,
			text:     `"a.b+c*d?e(f)g[h]i{j}k^l$m|n\\o", 1 2 3 4 5 10, 7 11,`,
		},

		// Vertical tab (\v) and non-ASCII spaces (\u00a0, \u3000) are NOT RE2 \s
		{
			name:     "vertical tab is non-space in RE2",
			username: "alice",
			text:     "\"alice\", 1\v2 3 4 5 6 7 8 9",
		},
		{
			name:     "vertical tab inside tokens 6 and 8",
			username: "alice",
			text:     "\"alice\", 1 2 3 4 5 6\v6 7 8\v8",
		},
		{
			name:     "vertical tab glues token 8 to second needle",
			username: "alice",
			text:     "\"alice\", 1 2 3 4 5 6 7 8\v\"alice\", 1 2 3 4 5 6 7 8",
		},
		{
			name:     "NBSP u00a0 is non-space in RE2",
			username: "alice",
			text:     "\"alice\", 1\u00a02 3 4 5 6 7 8 9",
		},
		{
			name:     "ideographic space u3000 is non-space in RE2",
			username: "alice",
			text:     "\"alice\", 1 2 3 4 5 6\u3000a 7 8\u3000b",
		},
		{
			name:     "only non-ASCII spaces yields partial match",
			username: "alice",
			text:     "\"alice\", 1\u00a02\u30003\v4\u00a05\u30006\v7\u00a08",
		},

		// Overlapping needles
		{
			name:     "overlapping needle matches leftmost with token 1 from overlap",
			username: `x","x`,
			text:     `"x","x","x", 1 2 3 4 5 6 7 8`,
		},
		{
			name:     "overlapping needle partial match does not retry",
			username: `x","x`,
			text:     `"x","x","x", 1 2 3 4 5 6`,
		},
		{
			name:     "second needle consumed inside token 1 is not duplicate",
			username: "alice",
			text:     `"alice", "alice", 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16`,
		},

		// Greedy 8th token boundaries
		{
			name:     "second needle glued to greedy token 8 is not duplicate",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 6 7 8"alice", 1 2 3 4 5 6 7 8`,
		},
		{
			name:     "second needle separated by space after token 8 is duplicate",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 6 7 8 "alice", 1 2 3 4 5 6 7 8`,
		},
		{
			name:     "needle with space glued to greedy token 8 splits at space",
			username: "a b",
			text:     `"a b", 1 2 3 4 5 6 7 8"a b", 1 2 3 4 5 6 7 8`,
		},
		{
			name:     "EOF immediately after token 8",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 6 7 8`,
		},
		{
			name:     "trailing spaces after token 8",
			username: "alice",
			text:     "\"alice\", 1 2 3 4 5 6 7 8   \t\n",
		},

		// Leading and trailing commas
		{
			name:     "leading and trailing commas stripped from tok6 and tok8",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 ,,,9,,, 7 ,,42,,`,
		},
		{
			name:     "all commas trimmed to empty string",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 ,,, 7 ,,,,`,
		},
		{
			name:     "internal commas preserved",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 ,1,0, 7 ,4,2,`,
		},

		// Partial matches
		{
			name:     "zero tokens after needle",
			username: "alice",
			text:     `"alice",`,
		},
		{
			name:     "only spaces after needle",
			username: "alice",
			text:     `"alice",    `,
		},
		{
			name:     "seven tokens after needle is partial miss",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 6 7`,
		},
		{
			name:     "multiple partial needles near end",
			username: "alice",
			text:     `"alice", 1 2 "alice", 3 4`,
		},
		{
			name:     "valid first match then partial second occurrence",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 6 7 8 "alice", 1 2 3 4 5 6 7`,
		},

		// Duplicate matches
		{
			name:     "two full matches use first match values and set Leaderboard",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 10, 7 20, noise "alice", 1 2 3 4 5 8, 7 50,`,
		},
		{
			name:     "three full matches set Leaderboard and use first match",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 9, 7 30, "alice", 1 2 3 4 5 8, 7 40, "alice", 1 2 3 4 5 7, 7 50,`,
		},
		{
			name:     "duplicate short-circuits before trailing text",
			username: "alice",
			text:     `"alice", 1 2 3 4 5 10, 7 15, "alice", 1 2 3 4 5 10, 7 15, ` + strings.Repeat("junk ", 200),
		},
		{
			name:     "needle with space repeated inside tokens splits across tokens",
			username: "a b",
			text:     `"a b", "a b", 2 3 4 5 6 7 8`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantStat, wantFound := referencePopulateStatistic(tc.username, tc.text)
			var gotStat Statistic
			gotFound := populateStatistic(&gotStat, userStatNeedle(tc.username), tc.text)
			if gotFound != wantFound || gotStat != wantStat {
				t.Fatalf("mismatch for username=%q text=%q:\ngot:  found=%v stat=%+v\nwant: found=%v stat=%+v",
					tc.username, tc.text, gotFound, gotStat, wantFound, wantStat)
			}
		})
	}

	t.Run("all 128 ASCII single-byte usernames", func(t *testing.T) {
		for b := range 128 {
			username := string([]byte{byte(b)})
			text := userStatNeedle(username) + ` 1 2 3 4 5 9, 7 25,`
			wantStat, wantFound := referencePopulateStatistic(username, text)
			var gotStat Statistic
			gotFound := populateStatistic(&gotStat, userStatNeedle(username), text)
			if gotFound != wantFound || gotStat != wantStat {
				t.Fatalf("mismatch for ASCII byte 0x%02x:\ngot:  found=%v stat=%+v\nwant: found=%v stat=%+v",
					b, gotFound, gotStat, wantFound, wantStat)
			}
		}
	})

	t.Run("all 256 separator byte values match RE2 whitespace", func(t *testing.T) {
		needle := userStatNeedle("alice")
		for b := range 256 {
			text := `"alice", 1` + string([]byte{byte(b)}) + `2 3 4 5 6 7 8 9`
			wantStat, wantFound := referencePopulateStatistic("alice", text)
			var gotStat Statistic
			gotFound := populateStatistic(&gotStat, needle, text)
			if gotFound != wantFound || gotStat != wantStat {
				t.Fatalf("mismatch for separator byte 0x%02x:\ngot:  found=%v stat=%+v\nwant: found=%v stat=%+v",
					b, gotFound, gotStat, wantFound, wantStat)
			}
		}
	})
}

func TestPopToLevel(t *testing.T) {
	formula := func(popLevel int) string {
		if popLevel <= 15 {
			return strconv.Itoa(16-popLevel) + "K"
		}
		return strconv.Itoa(popLevel-15) + "D"
	}

	for _, popLevel := range []int{-10, -1, 0, 1, 2, 14, 15, 16, 17, 21, 22, 23, 30, 100} {
		got := popToLevel(popLevel)
		want := formula(popLevel)
		if got != want {
			t.Errorf("popToLevel(%d) = %q, want %q", popLevel, got, want)
		}
	}
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		got := popToLevel(popLevel)
		want := formula(popLevel)
		if got != want {
			t.Errorf("popToLevel(%d) = %q, want %q", popLevel, got, want)
		}
	}
}

func TestFormatStatsExactOutput(t *testing.T) {
	leaderboards := map[int]string{
		1:  `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20, "bob", a b c d e 9, g 15,`,
		16: `"alice", a b c d e 8, g 75,`,
	}

	gotProfile, _ := formatProfileStats("alice", leaderboards, true)
	wantProfile := "```diff\n" +
		"====================================================\n" +
		"Skill Test Results: alice\n" +
		"====================================================\n" +
		"Highest Level Passed: 1D\n" +
		"Perfect Scores: 1\n" +
		"Leaderboard Placements: 1\n" +
		"====================================================\n" +
		"```"
	if gotProfile != wantProfile {
		t.Errorf("formatProfileStats truncated mismatch:\ngot:\n%s\nwant:\n%s", gotProfile, wantProfile)
	}

	fullProfile, _ := formatProfileStats("alice", leaderboards, false)
	if !strings.Contains(fullProfile, "15K: \t10/10  \t20 seconds \t (Global Top 100)\n") {
		t.Errorf("formatProfileStats full row format mismatch:\n%s", fullProfile)
	}

	gotCompareRes, err := formatComparisonStats("alice", "bob", leaderboards, true)
	if err != nil {
		t.Fatalf("formatComparisonStats: %v", err)
	}
	wantCompare := "```diff\n" +
		"=========================================================\n" +
		"Skill Test Comparison: alice vs bob\n" +
		"=========================================================\n" +
		"Highest Level Passed: 1D       | Highest Level Passed: 15K\n" +
		"Perfect Scores: 1              | Perfect Scores: 0\n" +
		"Global Leaderboards: 1         | Global Leaderboards: 0\n" +
		"=========================================================\n" +
		"+ Wins: 2\n" +
		"- Losses: 0\n" +
		"! Ties: 0\n" +
		"*** No Contest: 20\n" +
		"```"
	if gotCompareRes.formatted != wantCompare {
		t.Errorf("formatComparisonStats truncated mismatch:\ngot:\n%s\nwant:\n%s", gotCompareRes.formatted, wantCompare)
	}

	fullCompareRes, err := formatComparisonStats("alice", "bob", leaderboards, false)
	if err != nil {
		t.Fatalf("formatComparisonStats full: %v", err)
	}
	if !strings.Contains(fullCompareRes.formatted, "+   15K: 10/10  20s  (Top 100) | 9/10   15s              \n") {
		t.Errorf("formatComparisonStats full row format mismatch:\n%s", fullCompareRes.formatted)
	}

	t.Run("zero and one user found keep exact truncated and full output", func(t *testing.T) {
		var emptyProfileRows, emptyCompareRows strings.Builder
		for _, label := range popLevelLabels {
			fmt.Fprintf(&emptyProfileRows, "%-5s\tN/A    \tN/A        \t                 \n", label+":")
			fmt.Fprintf(&emptyCompareRows, "*** %-5sN/A    N/A            | N/A    N/A              \n", label+":")
		}

		zeroProfileTrunc, _ := formatProfileStats("alice", map[int]string{}, true)
		wantZeroProfileTrunc := "```diff\n" +
			"====================================================\n" +
			"Skill Test Results: alice\n" +
			"====================================================\n" +
			"Highest Level Passed: N/A\n" +
			"Perfect Scores: 0\n" +
			"Leaderboard Placements: 0\n" +
			"====================================================\n" +
			"```"
		if zeroProfileTrunc != wantZeroProfileTrunc {
			t.Errorf("zero profile truncated mismatch:\ngot:\n%q\nwant:\n%q", zeroProfileTrunc, wantZeroProfileTrunc)
		}

		zeroProfileFull, _ := formatProfileStats("alice", map[int]string{}, false)
		wantZeroProfileFull := "```diff\n" +
			"====================================================\n" +
			"Skill Test Results: alice\n" +
			"====================================================\n" +
			emptyProfileRows.String() +
			"====================================================\n" +
			"Highest Level Passed: N/A\n" +
			"Perfect Scores: 0\n" +
			"Leaderboard Placements: 0\n" +
			"====================================================\n" +
			"```"
		if zeroProfileFull != wantZeroProfileFull {
			t.Errorf("zero profile full mismatch:\ngot:\n%q\nwant:\n%q", zeroProfileFull, wantZeroProfileFull)
		}

		zeroCompareTrunc, err := formatComparisonStats("alice", "bob", map[int]string{}, true)
		if err != nil {
			t.Fatalf("formatComparisonStats zero truncated: %v", err)
		}
		wantZeroCompareTrunc := "```diff\n" +
			"=========================================================\n" +
			"Skill Test Comparison: alice vs bob\n" +
			"=========================================================\n" +
			"Highest Level Passed: N/A      | Highest Level Passed: N/A\n" +
			"Perfect Scores: 0              | Perfect Scores: 0\n" +
			"Global Leaderboards: 0         | Global Leaderboards: 0\n" +
			"=========================================================\n" +
			"+ Wins: 0\n" +
			"- Losses: 0\n" +
			"! Ties: 0\n" +
			"*** No Contest: 22\n" +
			"```"
		if zeroCompareTrunc.formatted != wantZeroCompareTrunc {
			t.Errorf("zero compare truncated mismatch:\ngot:\n%q\nwant:\n%q", zeroCompareTrunc.formatted, wantZeroCompareTrunc)
		}

		zeroCompareFull, err := formatComparisonStats("alice", "bob", map[int]string{}, false)
		if err != nil {
			t.Fatalf("formatComparisonStats zero full: %v", err)
		}
		wantZeroCompareFull := "```diff\n" +
			"=========================================================\n" +
			"Skill Test Comparison: alice vs bob\n" +
			"=========================================================\n" +
			emptyCompareRows.String() +
			"=========================================================\n" +
			"Highest Level Passed: N/A      | Highest Level Passed: N/A\n" +
			"Perfect Scores: 0              | Perfect Scores: 0\n" +
			"Global Leaderboards: 0         | Global Leaderboards: 0\n" +
			"=========================================================\n" +
			"+ Wins: 0\n" +
			"- Losses: 0\n" +
			"! Ties: 0\n" +
			"*** No Contest: 22\n" +
			"```"
		if zeroCompareFull.formatted != wantZeroCompareFull {
			t.Errorf("zero compare full mismatch:\ngot:\n%q\nwant:\n%q", zeroCompareFull.formatted, wantZeroCompareFull)
		}

		oneBoard := map[int]string{
			1: `"alice", a b c d e 10, g 20, "alice", a b c d e 10, g 20,`,
		}
		oneCompareFull, err := formatComparisonStats("alice", "bob", oneBoard, false)
		if err != nil {
			t.Fatalf("formatComparisonStats one full: %v", err)
		}
		wantOneCompareRows := strings.Replace(
			emptyCompareRows.String(),
			"*** 15K: N/A    N/A            | N/A    N/A              \n",
			"+   15K: 10/10  20s  (Top 100) | N/A    N/A              \n",
			1,
		)
		wantOneCompareFull := "```diff\n" +
			"=========================================================\n" +
			"Skill Test Comparison: alice vs bob\n" +
			"=========================================================\n" +
			wantOneCompareRows +
			"=========================================================\n" +
			"Highest Level Passed: 15K      | Highest Level Passed: N/A\n" +
			"Perfect Scores: 1              | Perfect Scores: 0\n" +
			"Global Leaderboards: 1         | Global Leaderboards: 0\n" +
			"=========================================================\n" +
			"+ Wins: 1\n" +
			"- Losses: 0\n" +
			"! Ties: 0\n" +
			"*** No Contest: 21\n" +
			"```"
		if oneCompareFull.formatted != wantOneCompareFull {
			t.Errorf("one compare full mismatch:\ngot:\n%q\nwant:\n%q", oneCompareFull.formatted, wantOneCompareFull)
		}
		if oneCompareFull.user1.userStats[1].Top100 != "" {
			t.Errorf("comparison userStats[1].Top100 = %q, want empty", oneCompareFull.user1.userStats[1].Top100)
		}
	})
}

var benchmarkFoundSink bool

func BenchmarkPopulateStatistic(b *testing.B) {
	filler := strings.Repeat(`"player_other", 101 202 303 404 505 9, 707 45, `, 1200)
	friendsOnlyText := filler + `"alice", 1 2 3 4 5 10, 7 23, `
	leaderboardText := `"alice", 1 2 3 4 5 10, 7 23, ` + filler + `"alice", 1 2 3 4 5 10, 7 23, ` + filler
	unicodeText := filler + `"\u56f4\u68cb", 1 2 3 4 5 9, 7 31, `

	cases := []struct {
		name     string
		username string
		text     string
	}{
		{"miss", "missing", filler},
		{"friends_only", "alice", friendsOnlyText},
		{"leaderboard_duplicate", "alice", leaderboardText},
		{"unicode_user", "围棋", unicodeText},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			needle := userStatNeedle(tc.username)
			var stat Statistic
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				benchmarkFoundSink = populateStatistic(&stat, needle, tc.text)
			}
		})
	}
}
