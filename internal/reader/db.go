package reader

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var DefaultSettings = map[string]string{
	"share_rank_stats":    "false",
	"learn_reading":       "true",
	"learn_session":       "true",
	"learn_exposure":      "false",
	"local_semantics":     "false",
	"share_outcomes":      "false",
	"experiment":          "off",
	"engagement_slider":   "0.55",
	"posts_per_blog":      "3",
	"feed_order":          string(OrderChronological),
	"recency_weight":      "0.45",
	"serendipity":         "0.35",
	"max_per_blog":        "2",
	"discovery_per_day":   "2",
	"discovery_scope":     string(DiscoveryScopeShared),
	"share_subscriptions": "false",
	"interest_topics":     "",

	"theme": string(ThemePaper),
}

type Feed struct {
	ID              int64     `json:"id"`
	Title           string    `json:"title"`
	FeedURL         string    `json:"feed_url"`
	SiteURL         string    `json:"site_url"`
	Description     string    `json:"description"`
	Folder          string    `json:"folder"`
	Level           FeedLevel `json:"level"`
	ETag            string    `json:"etag"`
	LastModified    string    `json:"last_modified"`
	LastFetchedAt   *string   `json:"last_fetched_at"`
	LastPublishedAt *string   `json:"last_published_at"`
	FetchError      string    `json:"fetch_error"`
	IconMime        string    `json:"icon_mime"`
	Tags            []string  `json:"tags"`
	AddedBy         string    `json:"added_by,omitempty"`
	CreatedAt       string    `json:"created_at"`
	RuleCount       int       `json:"rule_count,omitempty"`
}

type Post struct {
	votedAt         string
	driver          int
	Ticket          string        `json:"ticket,omitempty"`
	Position        int           `json:"position,omitempty"`
	Strategy        string        `json:"strategy,omitempty"`
	ID              int64         `json:"id"`
	FeedID          int64         `json:"feed_id"`
	GUID            string        `json:"guid"`
	Title           string        `json:"title"`
	URL             string        `json:"url"`
	Author          string        `json:"author"`
	PublishedAt     *string       `json:"published_at"`
	FetchedAt       string        `json:"fetched_at"`
	Summary         string        `json:"summary"`
	ContentHTML     string        `json:"content_html,omitempty"`
	WordCount       int           `json:"word_count"`
	Tags            []string      `json:"tags"`
	State           PostState     `json:"state"`
	OpenedAt        *string       `json:"opened_at"`
	ReadProgress    float64       `json:"read_progress"`
	ReadSeconds     float64       `json:"read_seconds"`
	Rating          int           `json:"rating"`
	DismissedAt     *string       `json:"dismissed_at"`
	SavedAt         *string       `json:"saved_at"`
	AudioURL        string        `json:"audio_url"`
	AudioMime       string        `json:"audio_mime"`
	AudioDuration   int           `json:"audio_duration"`
	MinifluxEntryID *int64        `json:"miniflux_entry_id,omitempty"`
	FeedTitle       string        `json:"feed_title,omitempty"`
	FeedSiteURL     string        `json:"feed_site_url,omitempty"`
	FeedLevel       FeedLevel     `json:"feed_level,omitempty"`
	MatchedRules    []MatchedRule `json:"matched_rules,omitempty"`
	PickScore       float64       `json:"pick_score,omitempty"`
	PickReason      string        `json:"pick_reason,omitempty"`
	ContentScore    *float64      `json:"content_score,omitempty"`
	PositiveTerms   []string      `json:"positive_terms,omitempty"`
	NegativeTerms   []string      `json:"negative_terms,omitempty"`
	IsDiscovery     bool          `json:"is_discovery,omitempty"`
	DiscoverySource string        `json:"discovery_source,omitempty"`
}

type FilterRule struct {
	ID        int64  `json:"id"`
	FeedID    int64  `json:"feed_id"`
	Field     string `json:"field"`
	Operator  string `json:"operator"`
	Value     string `json:"value"`
	CreatedAt string `json:"created_at"`
	Label     string `json:"label,omitempty"`
}

type MatchedRule struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

type MinifluxStateUpdate struct {
	PostID          int64
	MinifluxEntryID *int64
	Status          string // "read" | "unread"
	Starred         bool
	OpenedAt        string
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS rank_samples (
    week TEXT PRIMARY KEY, version TEXT NOT NULL, summary TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS feeds (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title TEXT NOT NULL,
    feed_url TEXT NOT NULL UNIQUE,
    site_url TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    folder TEXT NOT NULL DEFAULT '',
    level TEXT NOT NULL DEFAULT 'regular',
    etag TEXT NOT NULL DEFAULT '',
    last_modified TEXT NOT NULL DEFAULT '',
    last_fetched_at TEXT,
    last_published_at TEXT,
    fetch_error TEXT NOT NULL DEFAULT '',
    icon_data BLOB,
    icon_mime TEXT NOT NULL DEFAULT '',
    tags_json TEXT NOT NULL DEFAULT '[]',
    added_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS posts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    guid TEXT NOT NULL,
    title TEXT NOT NULL,
    url TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    published_at TEXT,
    fetched_at TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    content_html TEXT NOT NULL DEFAULT '',
    word_count INTEGER NOT NULL DEFAULT 0,
    tags_json TEXT NOT NULL DEFAULT '[]',
    state TEXT NOT NULL DEFAULT 'unread',
    opened_at TEXT,
    read_progress REAL NOT NULL DEFAULT 0.0,
    read_seconds REAL NOT NULL DEFAULT 0.0,
    rating INTEGER NOT NULL DEFAULT 0,
    dismissed_at TEXT,
    saved_at TEXT,
    audio_url TEXT NOT NULL DEFAULT '',
    audio_mime TEXT NOT NULL DEFAULT '',
    audio_duration INTEGER NOT NULL DEFAULT 0,
    miniflux_entry_id INTEGER,
    UNIQUE(feed_id, guid)
);

CREATE TABLE IF NOT EXISTS filter_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    field TEXT NOT NULL,
    operator TEXT NOT NULL,
    value TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS dismissed_suggestions (
    feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    signature TEXT NOT NULL,
    PRIMARY KEY (feed_id, signature)
);

CREATE TABLE IF NOT EXISTS discovery_feedback (
    url TEXT PRIMARY KEY,
    status TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_posts_feed_pub ON posts(feed_id, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_posts_pub ON posts(published_at DESC);
CREATE INDEX IF NOT EXISTS idx_filter_rules_feed ON filter_rules(feed_id);
`

const feedSelectCols = `id, title, feed_url, site_url, description, folder, level,
	etag, last_modified, last_fetched_at, last_published_at,
	fetch_error, icon_mime, tags_json, added_by, created_at`

const postMetaCols = `p.id, p.feed_id, p.guid, p.title, p.url, p.author, p.published_at,
	p.fetched_at, p.summary, p.word_count, p.tags_json, p.state,
	p.opened_at, p.read_progress, p.read_seconds, p.rating,
	p.dismissed_at, p.saved_at, p.audio_url, p.audio_mime, p.audio_duration,
	p.miniflux_entry_id, f.title, f.site_url, f.level`

func UTCNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

type DB struct {
	poolMetrics *analyticsDB // Set only on the shared Discovery database.
	sql         *sql.DB
}

func OpenDB(path string) (*DB, error) {
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Single writer/reader connection with WAL + busy_timeout eliminates SQLITE_BUSY.
	conn.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA busy_timeout = 10000",
	}
	for _, p := range pragmas {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("pragma %q: %w", p, err)
		}
	}

	d := &DB{sql: conn}
	if err := d.initSchema(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return d, nil
}

func (d *DB) Close() error {
	return d.sql.Close()
}

func (d *DB) initSchema() error {
	if _, err := d.sql.Exec(schemaSQL); err != nil {
		return err
	}
	// Auto-migrate older feedreader.db files cleanly
	feedMigrations := map[string]string{
		"icon_data": "ALTER TABLE feeds ADD COLUMN icon_data BLOB",
		"icon_mime": "ALTER TABLE feeds ADD COLUMN icon_mime TEXT NOT NULL DEFAULT ''",
		"tags_json": "ALTER TABLE feeds ADD COLUMN tags_json TEXT NOT NULL DEFAULT '[]'",
		"added_by":  "ALTER TABLE feeds ADD COLUMN added_by TEXT NOT NULL DEFAULT ''",
	}
	if err := d.ensureColumns("feeds", feedMigrations); err != nil {
		return err
	}
	postMigrations := map[string]string{
		"miniflux_entry_id": "ALTER TABLE posts ADD COLUMN miniflux_entry_id INTEGER",
		"dismissed_at":      "ALTER TABLE posts ADD COLUMN dismissed_at TEXT",
		"saved_at":          "ALTER TABLE posts ADD COLUMN saved_at TEXT",
		"audio_url":         "ALTER TABLE posts ADD COLUMN audio_url TEXT NOT NULL DEFAULT ''",
		"audio_mime":        "ALTER TABLE posts ADD COLUMN audio_mime TEXT NOT NULL DEFAULT ''",
		"audio_duration":    "ALTER TABLE posts ADD COLUMN audio_duration INTEGER NOT NULL DEFAULT 0",
		"state":             "ALTER TABLE posts ADD COLUMN state TEXT NOT NULL DEFAULT 'unread'",
	}
	if err := d.ensureColumns("posts", postMigrations); err != nil {
		return err
	}

	// Backfill explicit PostState for rows created before the state column existed
	_, _ = d.sql.Exec(`
		UPDATE posts
		SET state = CASE
			WHEN dismissed_at IS NOT NULL THEN 'dismissed'
			WHEN opened_at IS NOT NULL AND read_progress >= 0.90 THEN 'read'
			WHEN opened_at IS NOT NULL THEN 'in_progress'
			ELSE 'unread'
		END
		WHERE state = 'unread' AND (opened_at IS NOT NULL OR dismissed_at IS NOT NULL)
	`)

	for k, v := range DefaultSettings {
		if _, err := d.sql.Exec("INSERT OR IGNORE INTO settings (key, value) VALUES (?, ?)", k, v); err != nil {
			return err
		}
	}
	_, err := d.sql.Exec(learningSchema)
	return err
}

func (d *DB) ensureColumns(table string, migrations map[string]string) error {
	rows, err := d.sql.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()

	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		existing[name] = true
	}
	for col, alterSQL := range migrations {
		if !existing[col] {
			if _, err := d.sql.Exec(alterSQL); err != nil {
				return err
			}
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// Settings
// -----------------------------------------------------------------------------

func (d *DB) GetSettings() (map[string]string, error) {
	out := make(map[string]string, len(DefaultSettings))
	for k, v := range DefaultSettings {
		out[k] = v
	}
	rows, err := d.sql.Query("SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (d *DB) UpdateSetting(key, value string) error {
	_, err := d.sql.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

func (d *DB) DeleteSettings(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	placeholders := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		placeholders[i] = "?"
		args[i] = k
	}
	_, err := d.sql.Exec("DELETE FROM settings WHERE key IN ("+strings.Join(placeholders, ",")+")", args...)
	return err
}

// -----------------------------------------------------------------------------
// Feeds
// -----------------------------------------------------------------------------

func scanFeed(scanner interface{ Scan(...any) error }) (Feed, error) {
	var f Feed
	var levelStr, tagsJSON string
	var lastFetched, lastPub sql.NullString
	err := scanner.Scan(
		&f.ID, &f.Title, &f.FeedURL, &f.SiteURL, &f.Description, &f.Folder, &levelStr,
		&f.ETag, &f.LastModified, &lastFetched, &lastPub,
		&f.FetchError, &f.IconMime, &tagsJSON, &f.AddedBy, &f.CreatedAt,
	)
	if err != nil {
		return f, err
	}
	f.Level = FeedLevel(levelStr)
	if lastFetched.Valid {
		s := lastFetched.String
		f.LastFetchedAt = &s
	}
	if lastPub.Valid {
		s := lastPub.String
		f.LastPublishedAt = &s
	}
	f.Tags = parseTagsJSON(tagsJSON)
	return f, nil
}

func (d *DB) UpsertFeed(feedURL, title, siteURL, description, folder string, level FeedLevel) (Feed, bool, error) {
	normURL := strings.TrimSpace(feedURL)
	if _, err := ParseFeedLevel(string(level)); err != nil {
		level = LevelRegular
	}
	displayTitle := strings.TrimSpace(title)
	if displayTitle == "" {
		displayTitle = normURL
	}

	row := d.sql.QueryRow("SELECT "+feedSelectCols+" FROM feeds WHERE feed_url = ?", normURL)
	existing, err := scanFeed(row)
	if err == nil {
		if folder != "" && existing.Folder == "" {
			_, _ = d.sql.Exec("UPDATE feeds SET folder = ? WHERE id = ?", strings.TrimSpace(folder), existing.ID)
			existing.Folder = strings.TrimSpace(folder)
		}
		return existing, false, nil
	}

	now := UTCNowISO()
	res, err := d.sql.Exec(
		`INSERT INTO feeds (title, feed_url, site_url, description, folder, level, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		displayTitle, normURL, strings.TrimSpace(siteURL), strings.TrimSpace(description),
		strings.TrimSpace(folder), string(level), now,
	)
	if err != nil {
		return Feed{}, false, err
	}
	id, _ := res.LastInsertId()
	f, err := d.GetFeed(id)
	if err != nil || f == nil {
		return Feed{}, true, err
	}
	return *f, true, nil
}

func (d *DB) ListFeeds() ([]Feed, error) {
	rows, err := d.sql.Query("SELECT " + feedSelectCols + " FROM feeds ORDER BY LOWER(title) ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	feeds := []Feed{}
	for rows.Next() {
		f, err := scanFeed(rows)
		if err != nil {
			return nil, err
		}
		feeds = append(feeds, f)
	}
	return feeds, nil
}

func (d *DB) GetFeed(feedID int64) (*Feed, error) {
	row := d.sql.QueryRow("SELECT "+feedSelectCols+" FROM feeds WHERE id = ?", feedID)
	f, err := scanFeed(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (d *DB) UpdateFeedMeta(feedID int64, title *string, siteURL, description, etag, lastMod, lastFetched, fetchErr string) error {
	if title != nil {
		_, err := d.sql.Exec(
			`UPDATE feeds SET title = ?, site_url = ?, description = ?, etag = ?,
			 last_modified = ?, last_fetched_at = ?, fetch_error = ? WHERE id = ?`,
			*title, siteURL, description, etag, lastMod, lastFetched, fetchErr, feedID,
		)
		return err
	}
	_, err := d.sql.Exec(
		`UPDATE feeds SET site_url = ?, description = ?, etag = ?,
		 last_modified = ?, last_fetched_at = ?, fetch_error = ? WHERE id = ?`,
		siteURL, description, etag, lastMod, lastFetched, fetchErr, feedID,
	)
	return err
}

func (d *DB) UpdateFeedFetchStatus(feedID int64, lastFetched, fetchErr string) error {
	_, err := d.sql.Exec("UPDATE feeds SET last_fetched_at = ?, fetch_error = ? WHERE id = ?", lastFetched, fetchErr, feedID)
	return err
}

func (d *DB) SetFeedAddedBy(feedID int64, username string) error {
	_, err := d.sql.Exec("UPDATE feeds SET added_by = ? WHERE id = ?", strings.TrimSpace(username), feedID)
	return err
}

// syncedPoolFolder marks shared pool feeds that the subscription sync manages.
// It stores no identity: every synced feed carries the same value, and only the
// reconciliation adds or removes them.
const syncedPoolFolder = "__subscriptions__"

// IsSyncedPool reports whether a shared pool feed was added by the subscription sync.
func (f Feed) IsSyncedPool() bool {
	return f.Level == LevelPool && f.Folder == syncedPoolFolder
}

func (d *DB) UpdateFeedLevel(feedID int64, level FeedLevel) (*Feed, error) {
	if _, err := ParseFeedLevel(string(level)); err != nil {
		return nil, err
	}
	if _, err := d.sql.Exec("UPDATE feeds SET level = ? WHERE id = ?", string(level), feedID); err != nil {
		return nil, err
	}
	return d.GetFeed(feedID)
}

func (d *DB) UpdateFeedTags(feedID int64, tags []string) (*Feed, error) {
	clean := NormalizeTags(tags)
	raw, _ := json.Marshal(clean)
	if _, err := d.sql.Exec("UPDATE feeds SET tags_json = ? WHERE id = ?", string(raw), feedID); err != nil {
		return nil, err
	}
	return d.GetFeed(feedID)
}

func (d *DB) DeleteFeed(feedID int64) (bool, error) {
	res, err := d.sql.Exec("DELETE FROM feeds WHERE id = ?", feedID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (d *DB) GetFeedIcon(feedID int64) ([]byte, string, error) {
	var data []byte
	var mime string
	err := d.sql.QueryRow("SELECT icon_data, icon_mime FROM feeds WHERE id = ?", feedID).Scan(&data, &mime)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	return data, mime, err
}

func (d *DB) SetFeedIcon(feedID int64, data []byte, mime string) error {
	_, err := d.sql.Exec("UPDATE feeds SET icon_data = ?, icon_mime = ? WHERE id = ?", data, mime, feedID)
	return err
}

// -----------------------------------------------------------------------------
// Posts
// -----------------------------------------------------------------------------

func scanPostMeta(scanner interface{ Scan(...any) error }, withContent bool) (Post, error) {
	var p Post
	var tagsJSON, stateStr, feedLevelStr string
	var pubAt, openedAt, dismissedAt, savedAt sql.NullString
	var mfID sql.NullInt64

	var err error
	if withContent {
		err = scanner.Scan(
			&p.ID, &p.FeedID, &p.GUID, &p.Title, &p.URL, &p.Author, &pubAt,
			&p.FetchedAt, &p.Summary, &p.ContentHTML, &p.WordCount, &tagsJSON, &stateStr,
			&openedAt, &p.ReadProgress, &p.ReadSeconds, &p.Rating,
			&dismissedAt, &savedAt, &p.AudioURL, &p.AudioMime, &p.AudioDuration,
			&mfID, &p.FeedTitle, &p.FeedSiteURL, &feedLevelStr,
		)
	} else {
		err = scanner.Scan(
			&p.ID, &p.FeedID, &p.GUID, &p.Title, &p.URL, &p.Author, &pubAt,
			&p.FetchedAt, &p.Summary, &p.WordCount, &tagsJSON, &stateStr,
			&openedAt, &p.ReadProgress, &p.ReadSeconds, &p.Rating,
			&dismissedAt, &savedAt, &p.AudioURL, &p.AudioMime, &p.AudioDuration,
			&mfID, &p.FeedTitle, &p.FeedSiteURL, &feedLevelStr,
		)
	}
	if err != nil {
		return p, err
	}
	p.Tags = parseTagsJSON(tagsJSON)
	if pubAt.Valid {
		s := pubAt.String
		p.PublishedAt = &s
	}
	if openedAt.Valid {
		s := openedAt.String
		p.OpenedAt = &s
	}
	if dismissedAt.Valid {
		s := dismissedAt.String
		p.DismissedAt = &s
	}
	if savedAt.Valid {
		s := savedAt.String
		p.SavedAt = &s
	}
	if mfID.Valid {
		v := mfID.Int64
		p.MinifluxEntryID = &v
	}
	p.FeedLevel = FeedLevel(feedLevelStr)
	if stateStr != "" {
		p.State = PostState(stateStr)
	} else {
		p.State = DerivePostState(openedAt.String, dismissedAt.String, p.ReadProgress)
	}
	return p, nil
}

func (d *DB) UpsertPosts(feedID int64, items []Post) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	now := UTCNowISO()
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
		INSERT INTO posts (
			feed_id, guid, title, url, author, published_at, fetched_at,
			summary, content_html, word_count, tags_json, state,
			audio_url, audio_mime, audio_duration
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unread', ?, ?, ?)
		ON CONFLICT(feed_id, guid) DO UPDATE SET
			title = excluded.title,
			url = CASE WHEN excluded.url != '' THEN excluded.url ELSE posts.url END,
			author = CASE WHEN excluded.author != '' THEN excluded.author ELSE posts.author END,
			published_at = COALESCE(excluded.published_at, posts.published_at),
			summary = CASE WHEN excluded.summary != '' THEN excluded.summary ELSE posts.summary END,
			content_html = CASE WHEN LENGTH(excluded.content_html) >= LENGTH(posts.content_html)
				THEN excluded.content_html ELSE posts.content_html END,
			word_count = CASE WHEN excluded.word_count > 0 THEN excluded.word_count ELSE posts.word_count END,
			tags_json = CASE WHEN posts.tags_json = '[]' THEN excluded.tags_json ELSE posts.tags_json END,
			audio_url = CASE WHEN excluded.audio_url != '' THEN excluded.audio_url ELSE posts.audio_url END,
			audio_mime = CASE WHEN excluded.audio_mime != '' THEN excluded.audio_mime ELSE posts.audio_mime END,
			audio_duration = CASE WHEN excluded.audio_duration > 0 THEN excluded.audio_duration ELSE posts.audio_duration END
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	count := 0
	for _, item := range items {
		tagsRaw, _ := json.Marshal(NormalizeTags(item.Tags))
		var pub any
		if item.PublishedAt != nil && *item.PublishedAt != "" {
			pub = *item.PublishedAt
		}
		res, err := stmt.Exec(
			feedID, item.GUID, item.Title, item.URL, item.Author, pub, now,
			item.Summary, item.ContentHTML, item.WordCount, string(tagsRaw),
			item.AudioURL, item.AudioMime, item.AudioDuration,
		)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			count++
		}
	}

	var latest sql.NullString
	_ = tx.QueryRow("SELECT MAX(COALESCE(published_at, fetched_at)) FROM posts WHERE feed_id = ?", feedID).Scan(&latest)
	if latest.Valid && latest.String != "" {
		_, _ = tx.Exec("UPDATE feeds SET last_published_at = ? WHERE id = ?", latest.String, feedID)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

const postFullCols = `p.id, p.feed_id, p.guid, p.title, p.url, p.author, p.published_at,
	p.fetched_at, p.summary, p.content_html, p.word_count, p.tags_json, p.state,
	p.opened_at, p.read_progress, p.read_seconds, p.rating,
	p.dismissed_at, p.saved_at, p.audio_url, p.audio_mime, p.audio_duration,
	p.miniflux_entry_id, f.title, f.site_url, f.level`

func (d *DB) GetPost(postID int64) (*Post, error) {
	row := d.sql.QueryRow(`
		SELECT `+postFullCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		WHERE p.id = ?`, postID)
	p, err := scanPostMeta(row, true)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (d *DB) GetPostsByIDs(ids []int64) ([]Post, error) {
	if len(ids) == 0 {
		return []Post{}, nil
	}
	if len(ids) > 200 {
		ids = ids[:200]
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := d.sql.Query(
		`SELECT `+postFullCols+` FROM posts p JOIN feeds f ON f.id = p.feed_id
		 WHERE p.id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Post{}
	for rows.Next() {
		p, err := scanPostMeta(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (d *DB) ListPostsForFeed(feedID int64, limit int) ([]Post, error) {
	rows, err := d.sql.Query(`
		SELECT `+postMetaCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		WHERE p.feed_id = ?
		ORDER BY COALESCE(p.published_at, p.fetched_at) DESC, p.id DESC
		LIMIT ?`, feedID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectPostMeta(rows)
}

func (d *DB) ListAllPostsMeta(limit int) ([]Post, error) {
	rows, err := d.sql.Query(`
		SELECT `+postMetaCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		ORDER BY COALESCE(p.published_at, p.fetched_at) DESC, p.id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectPostMeta(rows)
}

func (d *DB) ListSavedPosts(limit int) ([]Post, error) {
	rows, err := d.sql.Query(`
		SELECT `+postMetaCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		WHERE p.saved_at IS NOT NULL
		ORDER BY p.saved_at DESC, COALESCE(p.published_at, p.fetched_at) DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectPostMeta(rows)
}

func (d *DB) ListContinueReading(limit int) ([]Post, error) {
	rows, err := d.sql.Query(`
		SELECT `+postMetaCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		WHERE p.state = 'in_progress'
		  AND p.read_progress >= 0.05
		  AND p.read_progress < 0.90
		ORDER BY p.opened_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectPostMeta(rows)
}

func collectPostMeta(rows *sql.Rows) ([]Post, error) {
	out := []Post{}
	for rows.Next() {
		p, err := scanPostMeta(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// TransitionPostReading applies an explicit PostState transition for open/progress events.
func (d *DB) TransitionPostReading(postID int64, opened bool, progress *float64, addSeconds float64) (*Post, error) {
	cur, err := d.GetPost(postID)
	if err != nil || cur == nil {
		return nil, err
	}

	newProgress := cur.ReadProgress
	if progress != nil {
		v := *progress
		if v < 0 {
			v = 0
		} else if v > 1 {
			v = 1
		}
		newProgress = v
	}
	newSeconds := cur.ReadSeconds
	if addSeconds > 0 {
		newSeconds += addSeconds
	}

	event := PostEventProgress
	if opened {
		event = PostEventOpen
	}
	nextState, err := NextPostState(cur.State, event, newProgress)
	if err != nil {
		return nil, err
	}

	var openedVal any
	if opened {
		openedVal = UTCNowISO()
	} else if cur.OpenedAt != nil {
		openedVal = *cur.OpenedAt
	}

	_, err = d.sql.Exec(
		`UPDATE posts SET state = ?, opened_at = ?, read_progress = ?, read_seconds = ? WHERE id = ?`,
		string(nextState), openedVal, newProgress, newSeconds, postID,
	)
	if err != nil {
		return nil, err
	}
	return d.GetPost(postID)
}

func (d *DB) SetPostRating(postID int64, rating int) (*Post, error) {
	if rating < -1 || rating > 1 {
		return nil, fmt.Errorf("rating must be -1, 0, or 1")
	}
	if _, err := d.sql.Exec("UPDATE posts SET rating = ? WHERE id = ?", rating, postID); err != nil {
		return nil, err
	}
	return d.GetPost(postID)
}

func (d *DB) TransitionPostDismiss(postID int64, dismissed bool) (*Post, error) {
	cur, err := d.GetPost(postID)
	if err != nil || cur == nil {
		return nil, err
	}
	if dismissed {
		nextState, _ := NextPostState(cur.State, PostEventDismiss, cur.ReadProgress)
		newRating := cur.Rating
		if newRating <= 0 {
			newRating = -1
		}
		_, err = d.sql.Exec(
			"UPDATE posts SET state = ?, dismissed_at = ?, rating = ? WHERE id = ?",
			string(nextState), UTCNowISO(), newRating, postID,
		)
	} else {
		nextState, _ := NextPostState(cur.State, PostEventRestore, cur.ReadProgress)
		newRating := cur.Rating
		if newRating == -1 {
			newRating = 0
		}
		_, err = d.sql.Exec(
			"UPDATE posts SET state = ?, dismissed_at = NULL, rating = ? WHERE id = ?",
			string(nextState), newRating, postID,
		)
	}
	if err != nil {
		return nil, err
	}
	return d.GetPost(postID)
}

// Discovery IDs belong to a separate database. Find the exact portable copy,
// including older saves outside the feed's most recent page. A URL identifies
// the same story across pools whose feed-local GUIDs need not be unique.
func (d *DB) discoveryCopy(dp *Post, create bool) (*Post, error) {
	host := extractHost(dp.URL)
	title := firstNonEmpty(host, dp.FeedTitle)
	feedURL := "discovery://" + title
	guid := firstNonEmpty(dp.URL, dp.GUID)
	var id int64
	err := d.sql.QueryRow(`SELECT p.id FROM posts p JOIN feeds f ON f.id=p.feed_id
		WHERE f.feed_url=? AND p.url=? AND (p.url<>'' OR p.guid=?) LIMIT 1`, feedURL, dp.URL, guid).Scan(&id)
	if err == nil {
		return d.GetPost(id)
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	if !create {
		return nil, nil
	}
	feed, _, err := d.UpsertFeed(feedURL, title, "https://"+host, "", "Discovered", LevelBookmark)
	if err != nil {
		return nil, err
	}
	copyPost := *dp
	copyPost.GUID = guid
	if _, err := d.UpsertPosts(feed.ID, []Post{copyPost}); err != nil {
		return nil, err
	}
	if err := d.sql.QueryRow(`SELECT id FROM posts WHERE feed_id=? AND guid=?`, feed.ID, guid).Scan(&id); err != nil {
		return nil, err
	}
	return d.GetPost(id)
}

func (d *DB) SetPostSaved(postID int64, saved bool) (*Post, error) {
	cur, err := d.GetPost(postID)
	if err != nil || cur == nil {
		return nil, err
	}
	if saved {
		nextState := cur.State
		if nextState == PostDismissed {
			nextState, _ = NextPostState(cur.State, PostEventRestore, cur.ReadProgress)
		}
		_, err = d.sql.Exec(
			"UPDATE posts SET saved_at = ?, dismissed_at = NULL, state = ? WHERE id = ?",
			UTCNowISO(), string(nextState), postID,
		)
	} else {
		_, err = d.sql.Exec("UPDATE posts SET saved_at = NULL WHERE id = ?", postID)
	}
	if err != nil {
		return nil, err
	}
	return d.GetPost(postID)
}

func (d *DB) UpdatePostTags(postID int64, tags []string) (*Post, error) {
	raw, _ := json.Marshal(NormalizeTags(tags))
	res, err := d.sql.Exec("UPDATE posts SET tags_json = ? WHERE id = ?", string(raw), postID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	return d.GetPost(postID)
}

func (d *DB) UpdatePostContent(postID int64, contentHTML, summary string, wordCount int) (*Post, error) {
	res, err := d.sql.Exec(
		`UPDATE posts SET content_html = ?,
		 summary = CASE WHEN ? != '' THEN ? ELSE summary END,
		 word_count = ? WHERE id = ?`,
		contentHTML, summary, summary, wordCount, postID,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	return d.GetPost(postID)
}

func (d *DB) ApplyMinifluxStates(updates []MinifluxStateUpdate) (markedRead, markedUnread, starredSynced int, err error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, u := range updates {
		var openedAt, savedAt, stateStr sql.NullString
		var progress float64
		var rating int
		err := tx.QueryRow(
			"SELECT opened_at, read_progress, rating, saved_at, state FROM posts WHERE id = ?",
			u.PostID,
		).Scan(&openedAt, &progress, &rating, &savedAt, &stateStr)
		if err != nil {
			continue
		}

		curState := PostState(stateStr.String)
		newOpened := openedAt
		newProgress := progress
		nextState := curState
		ts := u.OpenedAt
		if ts == "" {
			ts = UTCNowISO()
		}

		switch u.Status {
		case "read":
			if !newOpened.Valid || newProgress < 1.0 {
				markedRead++
			}
			if !newOpened.Valid {
				newOpened = sql.NullString{String: ts, Valid: true}
			}
			if newProgress < 1.0 {
				newProgress = 1.0
			}
			nextState, _ = NextPostState(curState, PostEventMarkRead, 1.0)
		case "unread":
			if newOpened.Valid || newProgress > 0 {
				markedUnread++
			}
			newOpened = sql.NullString{}
			newProgress = 0.0
			nextState, _ = NextPostState(curState, PostEventMarkUnread, 0.0)
		}

		newRating := rating
		newSaved := savedAt
		if u.Starred {
			if !newSaved.Valid {
				newSaved = sql.NullString{String: ts, Valid: true}
				starredSynced++
			}
			if newRating == 0 {
				newRating = 1
			}
		}

		var mfArg any
		if u.MinifluxEntryID != nil {
			mfArg = *u.MinifluxEntryID
		}
		_, err = tx.Exec(
			`UPDATE posts SET state = ?, opened_at = ?, read_progress = ?, rating = ?, saved_at = ?, miniflux_entry_id = ?
			 WHERE id = ?`,
			string(nextState), newOpened, newProgress, newRating, newSaved, mfArg, u.PostID,
		)
		if err != nil {
			return 0, 0, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return markedRead, markedUnread, starredSynced, nil
}

// -----------------------------------------------------------------------------
// Filter Rules, Dismissed Suggestions, Search
// -----------------------------------------------------------------------------

func (d *DB) ListRules(feedID *int64) ([]FilterRule, error) {
	var rows *sql.Rows
	var err error
	if feedID == nil {
		rows, err = d.sql.Query("SELECT id, feed_id, field, operator, value, created_at FROM filter_rules ORDER BY id ASC")
	} else {
		rows, err = d.sql.Query("SELECT id, feed_id, field, operator, value, created_at FROM filter_rules WHERE feed_id = ? ORDER BY id ASC", *feedID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FilterRule{}
	for rows.Next() {
		var r FilterRule
		if err := rows.Scan(&r.ID, &r.FeedID, &r.Field, &r.Operator, &r.Value, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Label = FormatRuleLabel(r)
		out = append(out, r)
	}
	return out, nil
}

func (d *DB) AddRule(feedID int64, field, operator, value string) (FilterRule, error) {
	now := UTCNowISO()
	val := strings.TrimSpace(value)
	res, err := d.sql.Exec(
		"INSERT INTO filter_rules (feed_id, field, operator, value, created_at) VALUES (?, ?, ?, ?, ?)",
		feedID, field, operator, val, now,
	)
	if err != nil {
		return FilterRule{}, err
	}
	id, _ := res.LastInsertId()
	r := FilterRule{ID: id, FeedID: feedID, Field: field, Operator: operator, Value: val, CreatedAt: now}
	r.Label = FormatRuleLabel(r)
	return r, nil
}

func (d *DB) DeleteRule(ruleID int64) (bool, error) {
	res, err := d.sql.Exec("DELETE FROM filter_rules WHERE id = ?", ruleID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (d *DB) ListDismissedSuggestions(feedID int64) (map[string]bool, error) {
	rows, err := d.sql.Query("SELECT signature FROM dismissed_suggestions WHERE feed_id = ?", feedID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sig string
		if err := rows.Scan(&sig); err != nil {
			return nil, err
		}
		out[sig] = true
	}
	return out, nil
}

func (d *DB) DismissSuggestion(feedID int64, sig string) error {
	_, err := d.sql.Exec("INSERT OR IGNORE INTO dismissed_suggestions (feed_id, signature) VALUES (?, ?)", feedID, sig)
	return err
}

// DiscoveryFeedback records per-user dismiss/open state for shared discovery.db posts
// inside each user's portable SQLite database.
type DiscoveryFeedback struct {
	createdAt string
	URL       string
	Status    string // "dismissed" | "opened"
	Title     string
	Summary   string
}

func (d *DB) SetDiscoveryFeedback(postURL, status, title, summary string) error {
	u := strings.TrimSpace(postURL)
	if u == "" {
		return nil
	}
	if status == "" {
		_, err := d.sql.Exec("DELETE FROM discovery_feedback WHERE url = ?", u)
		return err
	}
	_, err := d.sql.Exec(`
		INSERT INTO discovery_feedback (url, status, title, summary, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET status = excluded.status, created_at = excluded.created_at`,
		u, status, title, summary, UTCNowISO(),
	)
	return err
}

func (d *DB) ListDiscoveryFeedback() (map[string]DiscoveryFeedback, error) {
	rows, err := d.sql.Query("SELECT url, status, title, summary, created_at FROM discovery_feedback")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DiscoveryFeedback{}
	for rows.Next() {
		var fb DiscoveryFeedback
		if err := rows.Scan(&fb.URL, &fb.Status, &fb.Title, &fb.Summary, &fb.createdAt); err != nil {
			return nil, err
		}
		out[strings.ToLower(fb.URL)] = fb
	}
	return out, nil
}

// ExportSnapshot writes a clean, self-contained SQLite copy using VACUUM INTO
// so the user can take their entire database to another instance/app.
func (d *DB) ExportSnapshot(destPath string) error {
	escaped := strings.ReplaceAll(destPath, "'", "''")
	_, err := d.sql.Exec(fmt.Sprintf("VACUUM INTO '%s'", escaped))
	return err
}

func (d *DB) Search(query string, limit int) ([]Feed, []Post, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return []Feed{}, []Post{}, nil
	}
	likePat := "%" + q + "%"
	prefixPat := q + "%"

	fRows, err := d.sql.Query(`
		SELECT `+feedSelectCols+`
		FROM feeds
		WHERE LOWER(title) LIKE ? OR LOWER(site_url) LIKE ? OR LOWER(folder) LIKE ? OR LOWER(tags_json) LIKE ?
		ORDER BY CASE WHEN LOWER(title) LIKE ? THEN 0 WHEN LOWER(title) LIKE ? THEN 1 ELSE 2 END, LOWER(title) ASC
		LIMIT ?`,
		likePat, likePat, likePat, likePat, prefixPat, likePat, limit,
	)
	if err != nil {
		return nil, nil, err
	}
	defer fRows.Close()
	feeds := []Feed{}
	for fRows.Next() {
		f, err := scanFeed(fRows)
		if err != nil {
			return nil, nil, err
		}
		feeds = append(feeds, f)
	}

	pRows, err := d.sql.Query(`
		SELECT `+postMetaCols+`
		FROM posts p JOIN feeds f ON f.id = p.feed_id
		WHERE LOWER(p.title) LIKE ? OR LOWER(p.summary) LIKE ? OR LOWER(p.tags_json) LIKE ? OR LOWER(f.title) LIKE ?
		ORDER BY CASE WHEN LOWER(p.title) LIKE ? THEN 0 ELSE 1 END, COALESCE(p.published_at, p.fetched_at) DESC
		LIMIT ?`,
		likePat, likePat, likePat, likePat, prefixPat, limit,
	)
	if err != nil {
		return nil, nil, err
	}
	defer pRows.Close()
	posts, err := collectPostMeta(pRows)
	return feeds, posts, err
}

func NormalizeTags(tags []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range tags {
		t := strings.TrimLeft(strings.TrimSpace(raw), "#")
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
		if len(out) >= 25 {
			break
		}
	}
	return out
}

func parseTagsJSON(raw string) []string {
	if raw == "" || raw == "[]" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		return []string{}
	}
	return out
}
