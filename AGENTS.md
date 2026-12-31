# Working on Calm Reader

Guidance for coding agents and contributors. End-user docs live in `README.md`
(build & run) and in the API reference the app serves at `/docs/api`.

## Project snapshot

A calm, single-binary, SQLite-backed feed & podcast reader (Go + embedded PWA)
built around dynomight's [Why people don't use RSS readers](https://dynomight.net/feed-readers/) design criteria.

- `cmd/calm-reader/` — entry point and CLI flags
- `internal/reader/` — all server logic:
  - `server.go` — net/http mux, routes, handlers, gzip middleware
  - `auth.go` — users, sessions, API tokens (`SystemDB`)
  - `db.go` — per-user content database (feeds, posts, rules, settings)
  - `fetcher.go`, `miniflux.go`, `substack.go` — fetching and sync
  - `selection.go`, `curation.go`, `baseline.go` — Reading Garden ranking
  - `learning.go`, `outcomes.go`, `rank_health.go` — learning, outcomes, reports
  - `mcp.go` — MCP endpoint (`POST /mcp`, JSON-RPC 2.0)
- `web/` — embedded PWA. `web/embed.go` embeds `web/static`; assets ship inside
  the binary, so **a rebuild is required** for static changes to be served.
  The service-worker shell version is a hash of `index.html`/`styles.css`/
  `app.js`/`manifest.webmanifest`, so asset changes refresh the PWA cache
  automatically.
- Storage: `system.db` (users, sessions, tokens), one portable SQLite DB per
  user under `<data-dir>/users/`, shared `discovery.db` (Discovery pools),
  `analytics.db` (counters beside `system.db`).

Build and test:

```bash
go build -o calm-reader ./cmd/calm-reader
go test ./...
```

## Interface text

Keep user-facing text out of JavaScript. Put static views in HTML templates and dynamic messages in the `ui-copy` JSON block in `web/static/index.html`. Both arrive with the initial page and work offline. Use API responses for content that depends on server data. Escape dynamic values before inserting them into HTML. The existing `chefs-choice` API mode and saved preference select Reading Garden.

## API docs maintenance

- The HTTP API reference lives in two embedded files served by the app:
  `web/static/docs/api.html` (plain HTML for humans, at `GET /docs/api`) and
  `web/static/docs/api.txt` (plain text for agents, at `GET /docs/api.txt`).
  Routes are registered in `internal/reader/server.go` (`Handler`).
- When endpoints change, update **both** files.
- A few privacy-sensitive endpoints deliberately reject `Authorization`
  headers (browser session only): the `share_rank_stats` and
  `share_subscriptions` setting changes and `PATCH /api/algorithm/learning`.
  Keep them browser-only.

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
