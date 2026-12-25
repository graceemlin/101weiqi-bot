<div align="center">
  <img src="https://github.com/egonelbre/gophers/blob/master/vector/computer/gamer.svg" alt="Gamer Gopher logo" width="30%">

# 101weiqi-bot

A scraping tool for [Go](https://en.wikipedia.org/wiki/Go_(game)) puzzle skill test results

[![CI](https://github.com/graceemlin/101weiqi-bot/actions/workflows/ci.yml/badge.svg)](https://github.com/graceemlin/101weiqi-bot/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-MIT-00acc1?label=license&style=flat&labelColor=282c34&logo=open-source-initiative)](LICENSE)
</div>

---

101weiqi is a Chinese-language website for solving puzzles related to the board game [Go](https://en.wikipedia.org/wiki/Go_(game)).

On 101weiqi, there is no simple way to view another user's results across all [skill test levels](https://www.101weiqi.com/guan/). This Discord bot aggregates 101weiqi skill test data and makes it trivial to compare the results of your favorite puzzle solvers.

The bot uses [goquery](https://github.com/PuerkitoBio/goquery) for parsing webpages, [discordgo](https://github.com/bwmarrin/discordgo) for interacting with the Discord API, and [gonum/plot](https://github.com/gonum/plot) for data visualization.

## Screenshots

<img src="docs/profile.webp" alt="Example profile output from an earlier prefix-command release" width="49%"> <img src="docs/compare.webp" alt="Example compare output from an earlier prefix-command release" width="49%">

These screenshots show the output table and chart format from an earlier prefix-command release.

## Setup

Requires [Go](https://go.dev/dl/), a 101weiqi.com account, and a Discord bot application.

1. Create a Discord bot in the [Discord Developer Portal](https://discord.com/developers/applications):
   - Copy your Bot Token.
   - No privileged gateway intents are required.
   - Invite the bot to your server with OAuth2 → URL Generator using the `bot` and `applications.commands` scopes. Grant View Channels, Send Messages, and Attach Files (for `graph` histograms).
2. Clone the repository and download dependencies:
   ```sh
   git clone https://github.com/graceemlin/101weiqi-bot
   cd 101weiqi-bot
   go mod download
   ```
3. Set the required environment variables:
   ```sh
   export DISCORD_BOT_TOKEN="your-discord-bot-token"
   export WEIQI_USERNAME="your-101weiqi-username"
   export WEIQI_PASSWORD="your-101weiqi-password"
   ```
   - **Slash Command Sync (optional):** Set `DISCORD_GUILD_ID` to register commands in one server for fast testing instead of globally. Set `DISCORD_DISABLE_COMMAND_SYNC=true` (or `1`) to skip command sync on startup.
   - **Dedicated 101weiqi Account (recommended):** The bot automatically friends queried users to fetch non-Top-100 results and blocks lookups for `WEIQI_USERNAME`.
   - **Cache & Output Paths (optional):** Defaults come from `bot.DefaultConfig()` (`CacheDir: "cache"`, `CacheFile: "cache/friends.txt"`, `HistogramFile: "cache/histogram.png"`, with parent directories created automatically). Set `HistogramFile` to `""` to render PNG histograms in memory without disk writes.
   - **Help Message, Limits & URLs (optional):** Customize `HelpMessage`, `MaxConcurrentCommands`, `CommandCooldown`, `MaxFollowsPerHour`, timeouts, retry delays, or the 101weiqi URLs (`AttentionURL`, `HomeURL`, `LeaderboardURL`, `LoginURL`, `LoginWQURL`, `ProfileURL`) on `bot.Config` in `main.go`.
4. Run the bot:
   ```sh
   go run .
   ```
5. Run the unit tests:
   ```sh
   go test -race ./...
   ```

## Usage

- `/profile username:<user> [refresh] [truncate] [graph]` — Shows a user's skill test results across all levels (15K–7D) with highest level passed, perfect scores, and global leaderboard placements. Lookups for the bot's own 101weiqi account are blocked.
- `/compare user1:<user1> user2:<user2> [refresh] [truncate] [graph]` — Compares two users side by side with Discord `diff` highlighting, head-to-head results (wins, losses, ties, no contest), and summary statistics.
- `/help` — Sends the configured help message as an ephemeral reply.

### Options

| Option | Type | Description |
| :--- | :--- | :--- |
| `username` | String (required on `/profile`) | 101weiqi username to look up. |
| `user1`, `user2` | String (required on `/compare`) | Two 101weiqi usernames to compare. |
| `refresh` | Boolean (optional) | Forces a fresh fetch of the cached skill test leaderboards. |
| `truncate` | Boolean (optional) | Hides per-level rows and shows only the summary. |
| `graph` | Boolean (optional) | Attaches completion-time PNG histograms for the queried user(s). |

## Changelog

- **2026-12-25:** Migrated Discord commands to slash interactions (`/profile`, `/compare`, `/help`), removed the privileged Message Content intent, added session recovery and command limits, and hardened input validation and histogram rendering.
- **2026-12-24:** Committed `go.mod`/`go.sum`, moved credentials to environment variables (`DISCORD_BOT_TOKEN`, `WEIQI_USERNAME`, `WEIQI_PASSWORD`), replaced `log.Fatal` crashes in `bot` goroutines/handlers with error returns, closed retry HTTP response bodies, added mutex protection for caches, and added unit tests.
- **2026-12-09:** Refactored the `bot` package to idiomatic Go, improved startup/cache error handling, updated `main.go` defaults, and refreshed the README.
- **2025-11-18:** Unarchived 101weiqi-bot and added support for the updated 101weiqi.com interface.
- **2025-04-29:** 101weiqi-bot is currently non-functional as its data source, 101weiqi.com, is undergoing significant updates. Suspending development of this project until the 101weiqi.com website reaches operational stability.
- **2025-02-28:** Merged and adjusted @redreoicy's formatting PR.
- **2025-02-26:** Added a fetch delay to avoid exceeding rate limits, created a setup section in the README, merged and adjusted @redreoicy's formatting PR.
- **2025-02-18:** Added simple histograms, updated regex queries to support expanded character sets.
- **2025-02-11:** Added caching and concurrency to mitigate rate limiting concerns and improve performance.
- **2025-02-06:** Initial commit. Added login and friend request functions for retrieving skill test results outside of the global top 100.

## Attributions

- The logo is the "Gamer Gopher" designed by [Egon Elbre](https://github.com/egonelbre/gophers).
