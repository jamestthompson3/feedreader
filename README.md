# Calm Reader

A calm, single-binary, SQLite-backed feed & podcast reader (Go + embedded PWA) built around dynomight's [Why people don't use RSS readers](https://dynomight.net/feed-readers/) design criteria:

- **No unread counts** — calm recency timestamps instead of dread-inducing badges.
- **Bring Your Own Algorithm** — toggle between **Chronological** and **Reading Garden** (private time-weighted topic, author and format preferences, optional local semantic matching, adjustable exploration, grouped high-frequency feeds, and daily Discovery limits).
- **Low-stakes curation** — 5 subscription levels (`Pinned`, `Regular`, `Quiet`, `Bookmark`, `Pool`), explicit `Dismiss` feedback, per-blog filter rules & suggestions, editable feed/article tags, and Saved posts.
- **Podcasts & YouTube audio-only** — persistent bottom player with lock-screen Media Session controls, saved playback position, server-side audio proxy, and a background SHA-256 verified `yt-dlp` auto-updater.
- **Offline-first PWA** — automatic background text pre-caching (with automatic eviction after reading), explicit offline podcast downloads with iOS 206 Range slicing, and 6 reading color schemes (Garden, Sepia, E-Ink, E-Ink Dark, Dusk, Midnight).
- **Imports & Sync** — OPML 2.0, Substack subscriptions CSV, and Miniflux read/unread/starred sync.

## HTTP API

The PWA is just a client of a plain JSON-over-HTTP API. Create a Bearer token under **Settings → API tokens** and point scripts, agents or apps at the same endpoints — the full reference is served by the app at **`/docs/api`** (plain HTML, no frills), with a plain-text version for agents at **`/docs/api.txt`**. Both cover auth, token scopes, every endpoint, and the `POST /mcp` MCP server for LLM/tool integrations.

## Build & Run

```bash
go build -o calm-reader ./cmd/calm-reader
./calm-reader
```

On first run it walks you through creating an admin account (or pass `--admin-user` / `--admin-pass` for non-interactive setup).

Flags:
- `--host 0.0.0.0` — bind on LAN / Tailscale (default `127.0.0.1`)
- `--port 8000` — HTTP port (default `8000`)
- `--data-dir ./data` — directory for `system.db`, `discovery.db`, per-user `users/*.db`, and the auto-updated `yt-dlp` binary
- `--import-db feedreader.db` — adopt an existing single-user SQLite DB for the first admin user
- `--disable-signup` — turn off self-service account creation (admin can still add users)
- `--no-ytdlp-autoupdate` — disable background `yt-dlp` updates

### Cross-compile for Linux / Synology NAS

```bash
GOOS=linux GOARCH=amd64 go build -o calm-reader-linux-amd64 ./cmd/calm-reader
# or for ARM64 (Raspberry Pi / ARM NAS):
GOOS=linux GOARCH=arm64 go build -o calm-reader-linux-arm64 ./cmd/calm-reader
```
