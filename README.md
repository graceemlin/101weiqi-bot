<div align="center">
   <img src="https://github.com/egonelbre/gophers/blob/master/vector/computer/gamer.svg" width=30% height=30%> 

# 101weiqi-bot

A scraping tool for [Go](https://en.wikipedia.org/wiki/Go_(game)) puzzle skill test results

[![License](https://img.shields.io/badge/license-MIT-00acc1?label=license&style=flat&labelColor=282c34&logo=open-source-initiative)](LICENSE)
</div>

---

101weiqi is a Chinese language website for solving puzzles related to the board game [Go](https://en.wikipedia.org/wiki/Go_(game)). 

On 101weiqi, there is no simple way to view another user's results across all [skill test levels](https://www.101weiqi.com/guan/). This Discord bot aggregates 101weiqi skill test data and makes it trivial to compare the results of your favorite puzzle solvers.

The bot uses [goquery](https://github.com/PuerkitoBio/goquery) for parsing webpages, [discordgo](https://github.com/bwmarrin/discordgo) for interacting with the Discord API, and [gonum](https://github.com/gonum/plot) for data visualization. 

### Screenshots
<img src="https://github.com/graceemlin/101weiqi-bot/blob/main/docs/profile.webp" width=50% height=50%> <img src="https://github.com/graceemlin/101weiqi-bot/blob/main/docs/compare.webp" width=49% height=50%>

### Setting up 101weiqi-bot:
Requires [Go](https://go.dev/dl/), a 101weiqi.com account, and a Discord bot application.

1. Create a Discord bot in the [Discord Developer Portal](https://discord.com/developers/applications):
    * Copy your **Bot Token**.
    * Under **Bot → Privileged Gateway Intents**, enable **Message Content Intent** (required on startup).
    * Invite the bot to your server via **OAuth2 → URL Generator** (`bot` scope) with **View Channels**, **Send Messages**, and **Attach Files** (for `-g` charts) permissions.
2. Clone the repository and install dependencies:
   ```sh
   git clone https://github.com/graceemlin/101weiqi-bot
   cd 101weiqi-bot
   go mod init 101weiqi-bot
   go mod tidy
   ```
3. Configure `main.go`:
    * **Discord Bot Token:** Set `bot.BotToken`.
    * **101weiqi Credentials:** Set `bot.Username` and `bot.Password`. A dedicated 101weiqi account is recommended — the bot automatically friends queried users to fetch non-Top-100 results and disallows looking up `bot.Username` itself.
    * **Cache & Output Paths (optional):** `bot.CacheDir` (leaderboard caches, auto-created), `bot.CacheFile` (friend ID cache), and `bot.HistogramFile` (temporary PNG for `-g`) default to files inside `cache/`. If you move `CacheFile` or `HistogramFile` outside `CacheDir`, create its parent directory first.
    * **Help Message & URLs (optional):** Customize `bot.HelpMessage` if desired; 101weiqi URLs (`bot.AttentionURL`, `bot.HomeURL`, `bot.LeaderboardURL`, `bot.LoginURL`, `bot.LoginWQURL`) are preconfigured.
4. Run 101weiqi-bot:
   ```sh
   go run main.go
   ```

### Using 101weiqi-bot:
```
!profile <user> [-ftg]
   - Retrieves and analyzes skill test data for a 101weiqi user (other than the bot's own account), providing a performance overview for each skill test level.
   - Displays summary statistics:
      * Highest level passed
      * Perfect scores
      * Global leaderboard placements

!compare <user1> <user2> [-ftg]
   - Compares the skill test data of two users side-by-side using Discord diff syntax highlighting.
   - Tracks head-to-head results (wins, losses, ties, no contest) and overall summary statistics.

!help
   - Displays the configured help message.

Supported flags (combine multiple flags into one token, e.g. -fg or -ftg):
    -f : Forces a refresh of the cached skill test leaderboards.
    -t : Truncates the per-level table to show only the summary.
    -g : Outputs completion-time histograms for the queried user(s).
```

### Changelog 
 * **2026-12-09** : Refactored the `bot` package for readability and idiomatic Go conventions (camelCase naming, doc comments, grouped imports, `io.ReadAll`, early-return guards), added safer error/nil handling and fixed `saveFriendCache` temporary file creation for nested paths, updated `main.go` with renamed configuration fields and working defaults, and updated setup/usage docs in the README.
 * **2025-11-18** : Unarchived 101weiqi-bot and added support for the updated 101weiqi.com interface.
 * **2025-04-29** : 101weiqi-bot is currently non-functional as its data source, 101weiqi.com, is undergoing significant updates. Suspending development of this project until the 101weiqi.com website reaches operational stability.
 * **2025-02-28** : Merged and adjusted @redreoicy's formatting PR.
 * **2025-02-26** : Added a fetch delay to avoid exceeding rate limits, created a setup section in the README, merged and adjusted @redreoicy's formatting PR. 
 * **2025-02-18** : Added simple histograms, updated regex queries to support expanded character sets.
 * **2025-02-11** : Added caching and concurrency to mitigate rate limiting concerns and improve performance.
 * **2025-02-06** : Initial commit. Added login and friend request functions for retrieving skill test results outside of the global top 100.

### To do list:
* Slash command migration.
* Improve README.

### Attributions:
* The logo is the "Gamer Gopher" designed by [Egon Elbre](https://github.com/egonelbre/gophers).
