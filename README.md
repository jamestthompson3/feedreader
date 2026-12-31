# Calm Reader

A calm, single-binary, SQLite-backed feed & podcast reader (Go + embedded PWA) built around dynomight's [Why people don't use RSS readers](https://dynomight.net/feed-readers/) design criteria:

- **No unread counts** — calm recency timestamps instead of dread-inducing badges.
- **Bring Your Own Algorithm** — toggle between **Chronological** and **Reading Garden** (private time-weighted topic, author and format preferences, optional local semantic matching, adjustable exploration, grouped high-frequency feeds, and daily Discovery limits).
- **Low-stakes curation** — 5 subscription levels (`Pinned`, `Regular`, `Quiet`, `Bookmark`, `Pool`), explicit `Dismiss` feedback, per-blog filter rules & suggestions, editable feed/article tags, and Saved posts.
- **Podcasts & YouTube audio-only** — persistent bottom player with lock-screen Media Session controls, saved playback position, server-side audio proxy, and a background SHA-256 verified `yt-dlp` auto-updater.
- **Offline-first PWA** — automatic background text pre-caching (with automatic eviction after reading), explicit offline podcast downloads with iOS 206 Range slicing, and 6 reading color schemes (Garden, Sepia, E-Ink, E-Ink Dark, Dusk, Midnight).
- **Imports & Sync** — OPML 2.0, Substack subscriptions CSV, and Miniflux read/unread/starred sync.

## Reading Garden and privacy

**Settings → How Reading Garden uses your data** explains what the server saves and why. Calm Reader does not sell your data or send it to advertisers. The server operator can read your account data.

**Reading Garden: Your data** controls reading, recent-session emphasis, exposure memory and semantic matching. The personal-2 model uses titles, tags and excerpts; explicit topics work from the first recommendation. A bare open is neutral. Reading depth is discounted when the time spent is implausible for the text or audio length. The session proxy covers the last two hours; recent and established preferences have 10- and 180-day half-lives. Optional sparse word embeddings use shared title/tag contexts in your library, not a remote service or a pretrained model. Reset ignores previous feedback for learning while preserving the library, filters and declared topics.

**Serendipity** targets a fraction of main picks (35% for new accounts). Adjacent topics, neglected sources and wild cards rotate through the list subject to available inventory. Exposure memory adapts the mix using recent outcomes and downranks repeated misses. Discovery pools are separate: the server reserves up to the configured number of distinct pool items on list generation per UTC day, even before display. Opening or dismissing one does not replenish it. Turn Discovery off to explore subscriptions alone. The browser interleaves both sets; API collections remain separate.

**Preview my ranking** recalculates a private list, removes one score component at a time, and compares top positions with the baseline-1 shadow. Changes are descriptive, not evidence of enjoyment. Three separate choices are off by default:

- Weekly ranking statistics: one generated list summary per account/week. No article or account identifiers in the report.
- Outcome counts: first 20 distinct visible cards per account/day (35% visible for 750 ms or direct interaction). Local exposure memory can also use this mechanism without sharing. Opaque tickets associate flags with an item, not a clickstream. A meaningful read or listen requires at least half the content and a minimum duration scaled to length. Reads, likes, saves and subscriptions count as positive unless dismissed. Offline and expired tickets can be missed.
- Fixed vs. adaptive trial: randomized stable account assignment, requiring outcome sharing, reading and exposure memory. Compare arms within a week, not selected users across time. Only the adaptive arm changes strategy weights in response to previous outcomes.

**Algorithm health (Admin)** shows six completed UTC weeks. The server freezes each weekly result once, including weeks with too little data. It checks for missing reports on startup, daily and on admin request. Each version and outcome group requires at least 20 participating accounts and 100 picks or visible cards. Rates are account averages rounded to five percentage points; outcome sample sizes are rounded down. Approximate margins describe variation across account means, not causal proof. There are no arbitrary breakdowns, individual reports or external analytics. Thresholds and rounding are not formal anonymization. The server operator can read the portable account databases, including private item IDs and flags. Exposure rows expire after 14 calendar days; weekly contributions after six completed weeks. Cleanup runs on startup, daily and on use. Opting out clears the relevant unpublished contributions, not frozen reports or backups.

## Server health and analytics

**Settings → Server health (Admin)** shows seven UTC days of timings plus current Discovery inventory, errors, feeds without a check in 24 hours and refresh progress. The server stores two tables in `analytics.db` beside `system.db`:

- `daily_operations`: 90 UTC days of server work. Each row contains the completion day, operation, attempts, failures, total and maximum microseconds, and post writes. Full and partial refresh times measure elapsed time across parallel workers. A batch fails if any feed fails. Feed time includes retrieval, parsing, icon checks and SQLite writes. Index time measures nonempty post upserts, including updates. These times overlap. Personal feed crawls are excluded. Reading Garden timing covers selection, not profile construction. Bootstrap timings distinguish cache hits from builds. They measure handler work, not browser load time.
- `rank_reports`: frozen, consent-based weekly group results by algorithm version. JSON null means the result was suppressed. The server copies existing releases from older system databases without replacing frozen results. Keep this file with backups to preserve releases. The dashboard limits the date range, not the lifetime of published results.

Operational totals are independent of optional reading reports. They contain no URLs, IP addresses, usernames, item IDs, raw errors or reading events. Counts can still reveal activity on small servers. Restrict access to the database. The server saves counters every minute, on an admin health check and on clean close. A crash can lose unsaved counts.

## Interface text

Keep user-facing text out of JavaScript. Put static views in HTML templates and dynamic messages in the `ui-copy` JSON block in `web/static/index.html`. Both arrive with the initial page and work offline. Use API responses for content that depends on server data. Escape dynamic values before inserting them into HTML. The existing `chefs-choice` API mode and saved preference select Reading Garden.

## HTTP API

The PWA is just a client of a plain JSON-over-HTTP API. Create a Bearer token under **Settings → API tokens** and point scripts, agents or apps at the same endpoints — the full reference is served by the app at **`/docs/api`** (plain HTML, no frills), with a plain-text version for agents at **`/docs/api.txt`**. Both cover auth, token scopes, every endpoint, and the `POST /mcp` MCP server for LLM/tool integrations.

## Build & Run

```bash
go build -o calm-reader ./cmd/calm-reader
./calm-reader
```

Flags:
- `--host 0.0.0.0` — bind on LAN / Tailscale (default `127.0.0.1`)
- `--port 8000` — HTTP port (default `8000`)
- `--db feedreader.db` — SQLite file path
- `--data-dir ./data` — directory for the auto-updated `yt-dlp` binary
- `--no-ytdlp-autoupdate` — disable background `yt-dlp` updates

### Cross-compile for Linux / Synology NAS

```bash
GOOS=linux GOARCH=amd64 go build -o calm-reader-linux-amd64 ./cmd/calm-reader
# or for ARM64 (Raspberry Pi / ARM NAS):
GOOS=linux GOARCH=arm64 go build -o calm-reader-linux-arm64 ./cmd/calm-reader
```
