package reader

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Server struct {
	db       *DB
	fetcher  *Fetcher
	audio    *AudioManager
	refresh  *RefreshMachine
	staticFS fs.FS

	// In-memory Bootstrap Snapshot Cache for <1ms tab switches & loads
	cacheMu       sync.RWMutex
	bootstrapJSON []byte
	bootstrapIDs  []int64
}

func NewServer(db *DB, fetcher *Fetcher, audio *AudioManager, staticFS fs.FS) *Server {
	return &Server{
		db:       db,
		fetcher:  fetcher,
		audio:    audio,
		refresh:  NewRefreshMachine(),
		staticFS: staticFS,
	}
}

func (s *Server) invalidateBootstrap() {
	s.cacheMu.Lock()
	s.bootstrapJSON = nil
	s.bootstrapIDs = nil
	s.cacheMu.Unlock()
}

// Handler builds the standard library net/http router with gzip compression.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Embedded PWA assets
	mux.HandleFunc("GET /{$}", s.serveStaticFile("index.html", "text/html; charset=utf-8", ""))
	mux.HandleFunc("GET /manifest.webmanifest", s.serveStaticFile("manifest.webmanifest", "application/manifest+json", ""))
	mux.HandleFunc("GET /sw.js", s.serveStaticFile("sw.js", "application/javascript", "/"))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(s.staticFS))))

	// Bootstrap & Offline Text Bundle
	mux.HandleFunc("GET /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("GET /api/offline/text-bundle", s.handleOfflineTextBundle)

	// Individual Views (kept for direct API compatibility)
	mux.HandleFunc("GET /api/views/menu", s.handleMenuView)
	mux.HandleFunc("GET /api/views/saved", s.handleSavedView)
	mux.HandleFunc("GET /api/views/shelf", s.handleShelfView)
	mux.HandleFunc("GET /api/views/chefs-choice", s.handleChefsChoiceView)
	mux.HandleFunc("GET /api/algorithm", s.handleAlgorithm)

	// Feeds & Rules
	mux.HandleFunc("GET /api/feeds", s.handleListFeeds)
	mux.HandleFunc("POST /api/feeds", s.handleAddFeed)
	mux.HandleFunc("GET /api/feeds/{id}", s.handleFeedDetail)
	mux.HandleFunc("GET /api/feeds/{id}/icon", s.handleFeedIcon)
	mux.HandleFunc("PATCH /api/feeds/{id}", s.handleUpdateFeed)
	mux.HandleFunc("DELETE /api/feeds/{id}", s.handleDeleteFeed)
	mux.HandleFunc("POST /api/feeds/{id}/rules", s.handleCreateRule)
	mux.HandleFunc("DELETE /api/rules/{id}", s.handleDeleteRule)
	mux.HandleFunc("POST /api/feeds/{id}/suggestions/dismiss", s.handleDismissSuggestion)

	// Posts & Audio
	mux.HandleFunc("GET /api/posts/{id}", s.handleGetPost)
	mux.HandleFunc("PATCH /api/posts/{id}/reading", s.handlePostReading)
	mux.HandleFunc("PATCH /api/posts/{id}/rating", s.handlePostRating)
	mux.HandleFunc("POST /api/posts/{id}/dismiss", s.handlePostDismiss)
	mux.HandleFunc("POST /api/posts/{id}/save", s.handlePostSave)
	mux.HandleFunc("PATCH /api/posts/{id}/tags", s.handlePostTags)
	mux.HandleFunc("POST /api/posts/{id}/fetch-full", s.handlePostFetchFull)
	mux.HandleFunc("GET /api/posts/{id}/audio", s.handlePostAudio)

	// Search, OPML/Substack, Refresh, Settings, Miniflux
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("POST /api/opml/import", s.handleOpmlImport)
	mux.HandleFunc("GET /api/opml/export", s.handleOpmlExport)
	mux.HandleFunc("POST /api/refresh", s.handleRefresh)
	mux.HandleFunc("GET /api/refresh/status", s.handleRefreshStatus)
	mux.HandleFunc("PATCH /api/settings", s.handleUpdateSettings)
	mux.HandleFunc("GET /api/miniflux/config", s.handleMinifluxConfig)
	mux.HandleFunc("POST /api/miniflux/sync", s.handleMinifluxSync)
	mux.HandleFunc("DELETE /api/miniflux/config", s.handleMinifluxClear)

	return gzipMiddleware(mux)
}

func (s *Server) serveStaticFile(name, contentType, swAllowed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(s.staticFS, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		if swAllowed != "" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Service-Worker-Allowed", swAllowed)
		}
		_, _ = w.Write(data)
	}
}

// -----------------------------------------------------------------------------
// Bootstrap & Offline Bundle (Cached in memory for <1ms reads)
// -----------------------------------------------------------------------------

func (s *Server) assembleBootstrap() (map[string]any, []int64, error) {
	settings, err := s.db.GetSettings()
	if err != nil {
		return nil, nil, err
	}
	feeds, err := s.db.ListFeeds()
	if err != nil {
		return nil, nil, err
	}
	allPosts, err := s.db.ListAllPostsMeta(3000)
	if err != nil {
		return nil, nil, err
	}
	rules, err := s.db.ListRules(nil)
	if err != nil {
		return nil, nil, err
	}

	postsByFeed := map[int64][]Post{}
	for _, p := range allPosts {
		postsByFeed[p.FeedID] = append(postsByFeed[p.FeedID], p)
	}
	rulesByFeed := map[int64][]FilterRule{}
	for _, r := range rules {
		rulesByFeed[r.FeedID] = append(rulesByFeed[r.FeedID], r)
	}

	cfg := AlgorithmConfig{
		EngagementSlider: parseFloatSetting(settings, "engagement_slider", 0.55),
		RecencyWeight:    parseFloatSetting(settings, "recency_weight", 0.45),
		Serendipity:      parseFloatSetting(settings, "serendipity", 0.20),
		MaxPerBlog:       parseIntSetting(settings, "max_per_blog", 2),
		DiscoveryPerDay:  parseIntSetting(settings, "discovery_per_day", 2),
		InterestTopics:   settings["interest_topics"],
	}
	postsPerBlog := max(1, min(10, parseIntSetting(settings, "posts_per_blog", 3)))

	clf := NewContentClassifier().Fit(allPosts, cfg.EngagementSlider, cfg.InterestTopics)
	menu := BuildMenuView(feeds, postsByFeed, rulesByFeed, postsPerBlog, true, clf)
	chrono := map[string][]Post{
		"pinned":  flattenChrono(menu.Pinned),
		"regular": flattenChrono(menu.Regular),
		"quiet":   flattenChrono(menu.Quiet),
	}
	continueReading, _ := s.db.ListContinueReading(8)
	picks := BuildChefsChoice(feeds, allPosts, rulesByFeed, cfg, clf, 20)
	shownIDs := map[int64]bool{}
	for _, p := range picks {
		shownIDs[p.ID] = true
	}
	prolificGroups := BuildProlificGroups(feeds, allPosts, rulesByFeed, shownIDs, clf)
	discoveryPosts := BuildDiscoveryPicks(feeds, allPosts, rulesByFeed, clf, cfg.DiscoveryPerDay, cfg.InterestTopics)
	savedPosts, _ := s.db.ListSavedPosts(500)
	shelfBuckets := BuildShelfView(feeds, postsByFeed)

	feedsWithCounts := make([]Feed, len(feeds))
	poolFeeds := []Feed{}
	for i, f := range feeds {
		f.RuleCount = len(rulesByFeed[f.ID])
		feedsWithCounts[i] = f
		if f.Level.IsDiscoveryPool() {
			poolFeeds = append(poolFeeds, f)
		}
	}

	var visibleIDs []int64
	seen := map[int64]bool{}
	addIDs := func(list []Post) {
		for _, p := range list {
			if !seen[p.ID] && len(visibleIDs) < 150 {
				seen[p.ID] = true
				visibleIDs = append(visibleIDs, p.ID)
			}
		}
	}
	addIDs(continueReading)
	addIDs(discoveryPosts)
	addIDs(picks)
	addIDs(chrono["pinned"])
	addIDs(chrono["regular"])
	addIDs(chrono["quiet"])
	if len(savedPosts) > 50 {
		addIDs(savedPosts[:50])
	} else {
		addIDs(savedPosts)
	}
	if visibleIDs == nil {
		visibleIDs = []int64{}
	}

	snap := map[string]any{
		"chronological":    chrono,
		"continue_reading": continueReading,
		"chefs_choice": map[string]any{
			"posts":             picks,
			"discovery_posts":   discoveryPosts,
			"prolific_groups":   prolificGroups,
			"engagement_slider": cfg.EngagementSlider,
		},
		"saved":            savedPosts,
		"shelf":            shelfBuckets,
		"feeds":            feedsWithCounts,
		"pool_feeds":       poolFeeds,
		"learned_topics":   clf.TopLearnedTopics(15),
		"miniflux":         GetMinifluxConfig(s.db),
		"ytdlp":            s.audio.Status(),
		"settings":         settings,
		"refresh":          s.refresh.Snapshot(),
		"total_feeds":      len(feeds),
		"visible_post_ids": visibleIDs,
	}
	return snap, visibleIDs, nil
}

func flattenChrono(blogs []MenuBlog) []Post {
	out := []Post{}
	for _, b := range blogs {
		for _, p := range b.Posts {
			p.FeedTitle = b.Title
			p.FeedSiteURL = b.SiteURL
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return postTimestamp(out[i]) > postTimestamp(out[j])
	})
	return out
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	// Serve cached JSON immediately if valid and not currently refreshing
	if !s.refresh.Snapshot().Running {
		s.cacheMu.RLock()
		cached := s.bootstrapJSON
		s.cacheMu.RUnlock()
		if len(cached) > 0 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cached)
			return
		}
	}

	snap, ids, err := s.assembleBootstrap()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !s.refresh.Snapshot().Running {
		s.cacheMu.Lock()
		s.bootstrapJSON = raw
		s.bootstrapIDs = ids
		s.cacheMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func (s *Server) handleOfflineTextBundle(w http.ResponseWriter, r *http.Request) {
	rawIDs := strings.TrimSpace(r.URL.Query().Get("ids"))
	var ids []int64
	if rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			if v, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
				ids = append(ids, v)
			}
		}
	} else {
		s.cacheMu.RLock()
		ids = s.bootstrapIDs
		s.cacheMu.RUnlock()
		if len(ids) == 0 {
			_, ids, _ = s.assembleBootstrap()
		}
	}
	posts, err := s.db.GetPostsByIDs(ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"posts": posts, "count": len(posts)})
}

// -----------------------------------------------------------------------------
// Individual View Endpoints
// -----------------------------------------------------------------------------

func (s *Server) handleMenuView(w http.ResponseWriter, r *http.Request) {
	settings, _ := s.db.GetSettings()
	feeds, _ := s.db.ListFeeds()
	allPosts, _ := s.db.ListAllPostsMeta(3000)
	rules, _ := s.db.ListRules(nil)
	postsByFeed := map[int64][]Post{}
	for _, p := range allPosts {
		postsByFeed[p.FeedID] = append(postsByFeed[p.FeedID], p)
	}
	rulesByFeed := map[int64][]FilterRule{}
	for _, ru := range rules {
		rulesByFeed[ru.FeedID] = append(rulesByFeed[ru.FeedID], ru)
	}
	clf := NewContentClassifier().Fit(allPosts, parseFloatSetting(settings, "engagement_slider", 0.55), settings["interest_topics"])
	menu := BuildMenuView(feeds, postsByFeed, rulesByFeed, max(1, min(10, parseIntSetting(settings, "posts_per_blog", 3))), true, clf)
	cont, _ := s.db.ListContinueReading(8)
	writeJSON(w, 200, map[string]any{
		"pinned":           menu.Pinned,
		"regular":          menu.Regular,
		"quiet":            menu.Quiet,
		"continue_reading": cont,
		"settings":         settings,
		"refresh":          s.refresh.Snapshot(),
		"total_feeds":      len(feeds),
	})
}

func (s *Server) handleSavedView(w http.ResponseWriter, r *http.Request) {
	saved, _ := s.db.ListSavedPosts(500)
	feeds, _ := s.db.ListFeeds()
	writeJSON(w, 200, map[string]any{"posts": saved, "refresh": s.refresh.Snapshot(), "total_feeds": len(feeds)})
}

func (s *Server) handleShelfView(w http.ResponseWriter, r *http.Request) {
	feeds, _ := s.db.ListFeeds()
	allPosts, _ := s.db.ListAllPostsMeta(3000)
	postsByFeed := map[int64][]Post{}
	for _, p := range allPosts {
		postsByFeed[p.FeedID] = append(postsByFeed[p.FeedID], p)
	}
	settings, _ := s.db.GetSettings()
	writeJSON(w, 200, map[string]any{
		"buckets":     BuildShelfView(feeds, postsByFeed),
		"settings":    settings,
		"refresh":     s.refresh.Snapshot(),
		"total_feeds": len(feeds),
	})
}

func (s *Server) handleChefsChoiceView(w http.ResponseWriter, r *http.Request) {
	snap, _, err := s.assembleBootstrap()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cc := snap["chefs_choice"].(map[string]any)
	writeJSON(w, 200, map[string]any{
		"posts":             cc["posts"],
		"discovery_posts":   cc["discovery_posts"],
		"prolific_groups":   cc["prolific_groups"],
		"learned_topics":    snap["learned_topics"],
		"engagement_slider": cc["engagement_slider"],
		"settings":          snap["settings"],
		"refresh":           snap["refresh"],
		"total_feeds":       snap["total_feeds"],
	})
}

func (s *Server) handleAlgorithm(w http.ResponseWriter, r *http.Request) {
	snap, _, err := s.assembleBootstrap()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"settings":       snap["settings"],
		"learned_topics": snap["learned_topics"],
		"pool_feeds":     snap["pool_feeds"],
		"ytdlp":          snap["ytdlp"],
		"total_feeds":    snap["total_feeds"],
	})
}

// -----------------------------------------------------------------------------
// Feeds & Rules Handlers
// -----------------------------------------------------------------------------

func (s *Server) handleListFeeds(w http.ResponseWriter, r *http.Request) {
	feeds, _ := s.db.ListFeeds()
	rules, _ := s.db.ListRules(nil)
	counts := map[int64]int{}
	for _, ru := range rules {
		counts[ru.FeedID]++
	}
	for i := range feeds {
		feeds[i].RuleCount = counts[feeds[i].ID]
	}
	writeJSON(w, 200, map[string]any{"feeds": feeds, "refresh": s.refresh.Snapshot()})
}

func (s *Server) handleAddFeed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL   string `json:"url"`
		Level string `json:"level"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if body.Level == "" {
		body.Level = string(LevelRegular)
	}
	lvl, err := ParseFeedLevel(body.Level)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeErr(w, 400, "URL is required")
		return
	}

	feedURL, title, err := s.fetcher.DiscoverFeedURL(r.Context(), body.URL)
	if err != nil {
		writeErr(w, 400, "Could not reach URL: "+err.Error())
		return
	}
	feed, created, err := s.db.UpsertFeed(feedURL, title, "", "", "", lvl)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	newCount, fetchErr := s.fetcher.FetchSingleFeed(r.Context(), s.db, feed)
	s.invalidateBootstrap()

	updated, _ := s.db.GetFeed(feed.ID)
	if updated == nil {
		updated = &feed
	}
	fetchStatus := map[string]any{"status": "ok", "new_posts": newCount}
	if fetchErr != nil {
		fetchStatus = map[string]any{"status": "error", "error": fetchErr.Error(), "new_posts": 0}
	}
	writeJSON(w, 200, map[string]any{"feed": updated, "created": created, "fetch": fetchStatus})
}

func (s *Server) handleFeedDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	feed, err := s.db.GetFeed(id)
	if err != nil || feed == nil {
		writeErr(w, 404, "Feed not found")
		return
	}
	rules, _ := s.db.ListRules(&id)
	posts, _ := s.db.ListPostsForFeed(id, 250)
	for i := range posts {
		posts[i].MatchedRules = EvaluateRules(posts[i], rules)
	}
	dismissed, _ := s.db.ListDismissedSuggestions(id)
	suggestions := SuggestRulesForFeed(id, posts, rules, dismissed)
	writeJSON(w, 200, map[string]any{"feed": feed, "posts": posts, "rules": rules, "suggestions": suggestions})
}

func (s *Server) handleFeedIcon(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	feed, err := s.db.GetFeed(id)
	if err != nil || feed == nil {
		http.NotFound(w, r)
		return
	}
	data, mime, _ := s.db.GetFeedIcon(id)
	if mime == "" {
		data, mime = s.fetcher.FetchFavicon(r.Context(), feed.SiteURL, feed.FeedURL, "")
		if mime == "" {
			mime = "none"
		}
		_ = s.db.SetFeedIcon(id, data, mime)
	}
	if len(data) == 0 || mime == "none" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (s *Server) handleUpdateFeed(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	feed, err := s.db.GetFeed(id)
	if err != nil || feed == nil {
		writeErr(w, 404, "Feed not found")
		return
	}
	var body struct {
		Level *string  `json:"level"`
		Tags  []string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if body.Level != nil {
		lvl, err := ParseFeedLevel(*body.Level)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		feed, err = s.db.UpdateFeedLevel(id, lvl)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if body.Tags != nil {
		feed, err = s.db.UpdateFeedTags(id, body.Tags)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"feed": feed})
}

func (s *Server) handleDeleteFeed(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	deleted, err := s.db.DeleteFeed(id)
	if err != nil || !deleted {
		writeErr(w, 404, "Feed not found")
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	if feed, _ := s.db.GetFeed(id); feed == nil {
		writeErr(w, 404, "Feed not found")
		return
	}
	var body struct {
		Field    string `json:"field"`
		Operator string `json:"operator"`
		Value    string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	validFields := map[string]bool{"title": true, "word_count": true, "tag": true, "author": true}
	validOps := map[string]bool{"contains": true, "not_contains": true, "lt": true, "gt": true}
	if !validFields[body.Field] || !validOps[body.Operator] || strings.TrimSpace(body.Value) == "" {
		writeErr(w, 400, "invalid rule")
		return
	}
	if body.Field == "word_count" {
		if _, err := strconv.Atoi(strings.TrimSpace(body.Value)); err != nil {
			writeErr(w, 400, "word_count requires an integer")
			return
		}
	}
	rule, err := s.db.AddRule(id, body.Field, body.Operator, body.Value)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"rule": rule})
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid rule id")
		return
	}
	deleted, err := s.db.DeleteRule(id)
	if err != nil || !deleted {
		writeErr(w, 404, "Rule not found")
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) handleDismissSuggestion(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	var body struct {
		Signature string `json:"signature"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	_ = s.db.DismissSuggestion(id, body.Signature)
	writeJSON(w, 200, map[string]any{"dismissed": true})
}

// -----------------------------------------------------------------------------
// Posts & Audio Handlers
// -----------------------------------------------------------------------------

func (s *Server) handleGetPost(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := s.db.TransitionPostReading(id, true, nil, 0)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	s.invalidateBootstrap()
	if post.MinifluxEntryID != nil {
		go PushReadStatusToMiniflux(s.db, s.fetcher.Client, *post.MinifluxEntryID, "read")
	}
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": s.suggestionsForFeed(post.FeedID)})
}

func (s *Server) handlePostReading(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	var body struct {
		ReadProgress *float64 `json:"read_progress"`
		AddSeconds   float64  `json:"add_seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	post, err := s.db.TransitionPostReading(id, false, body.ReadProgress, body.AddSeconds)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostRating(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	var body struct {
		Rating int `json:"rating"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	post, err := s.db.SetPostRating(id, body.Rating)
	if err != nil || post == nil {
		writeErr(w, 400, "Could not update rating")
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": s.suggestionsForFeed(post.FeedID)})
}

func (s *Server) handlePostDismiss(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	dismissed := true
	var body struct {
		Dismissed *bool `json:"dismissed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Dismissed != nil {
		dismissed = *body.Dismissed
	}
	post, err := s.db.TransitionPostDismiss(id, dismissed)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	s.invalidateBootstrap()
	if post.MinifluxEntryID != nil {
		status := "unread"
		if dismissed {
			status = "read"
		}
		go PushReadStatusToMiniflux(s.db, s.fetcher.Client, *post.MinifluxEntryID, status)
	}
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": s.suggestionsForFeed(post.FeedID)})
}

func (s *Server) handlePostSave(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	saved := true
	var body struct {
		Saved *bool `json:"saved"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Saved != nil {
		saved = *body.Saved
	}
	post, err := s.db.SetPostSaved(id, saved)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	s.invalidateBootstrap()
	if post.MinifluxEntryID != nil {
		go PushSavedStatusToMiniflux(s.db, s.fetcher.Client, *post.MinifluxEntryID, saved)
	}
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostTags(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	var body struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	post, err := s.db.UpdatePostTags(id, body.Tags)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostFetchFull(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := s.db.GetPost(id)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	if post.URL == "" {
		writeErr(w, 400, "Post has no original URL")
		return
	}
	cleanHTML, summary, wc, err := s.fetcher.FetchFullArticle(r.Context(), post.URL)
	if err != nil {
		writeErr(w, 502, "Could not fetch full article: "+err.Error())
		return
	}
	if wc > post.WordCount {
		updated, _ := s.db.UpdatePostContent(id, cleanHTML, summary, wc)
		s.invalidateBootstrap()
		if updated != nil {
			post = updated
		}
		writeJSON(w, 200, map[string]any{"post": post, "fetched": true})
		return
	}
	writeJSON(w, 200, map[string]any{"post": post, "fetched": false})
}

func (s *Server) handlePostAudio(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	post, err := s.db.GetPost(id)
	if err != nil || post == nil || post.AudioURL == "" {
		http.NotFound(w, r)
		return
	}

	download := r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true"
	var streamURL, mediaType string
	headers := map[string]string{"User-Agent": UserAgent}

	if post.AudioMime != "audio/youtube" {
		if !download {
			http.Redirect(w, r, post.AudioURL, http.StatusFound)
			return
		}
		streamURL = post.AudioURL
		mediaType = firstNonEmpty(post.AudioMime, "audio/mpeg")
	} else {
		resolved, err := s.audio.ResolveYouTubeAudio(r.Context(), post.AudioURL)
		if err != nil {
			writeErr(w, 502, "Could not extract YouTube audio: "+err.Error())
			return
		}
		streamURL = resolved.StreamURL
		mediaType = resolved.Mime
		for k, v := range resolved.Headers {
			headers[k] = v
		}
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, streamURL, nil)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	for k, v := range headers {
		upReq.Header.Set(k, v)
	}
	if rng := r.Header.Get("Range"); rng != "" && !download {
		upReq.Header.Set("Range", rng)
	}

	proxyClient := &http.Client{Timeout: 0} // streaming audio
	upResp, err := proxyClient.Do(upReq)
	if err != nil {
		writeErr(w, 502, "Upstream audio error: "+err.Error())
		return
	}
	defer upResp.Body.Close()

	if upResp.StatusCode >= 400 {
		writeErr(w, 502, fmt.Sprintf("Upstream audio HTTP %d", upResp.StatusCode))
		return
	}

	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Accept-Ranges", "bytes")
	if cl := upResp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	if cr := upResp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	w.WriteHeader(upResp.StatusCode)
	_, _ = io.Copy(w, upResp.Body)
}

// -----------------------------------------------------------------------------
// Search, OPML/Substack, Refresh, Settings, Miniflux
// -----------------------------------------------------------------------------

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	feeds, posts, err := s.db.Search(r.URL.Query().Get("q"), 20)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"feeds": feeds, "posts": posts})
}

func (s *Server) handleOpmlImport(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		writeErr(w, 400, "Could not parse uploaded file")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "Missing file field")
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 10<<20))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}

	parsed := ParseImportFile(raw, hdr.Filename)
	if len(parsed) == 0 {
		writeErr(w, 400, "No feeds found in OPML/CSV file")
		return
	}

	var importedIDs []int64
	existingCount := 0
	for _, item := range parsed {
		f, created, err := s.db.UpsertFeed(item.FeedURL, item.Title, item.SiteURL, item.Description, item.Folder, LevelRegular)
		if err != nil {
			continue
		}
		if created {
			importedIDs = append(importedIDs, f.ID)
		} else {
			existingCount++
		}
	}
	s.invalidateBootstrap()

	shouldFetch := r.URL.Query().Get("fetch") != "false"
	if shouldFetch && len(importedIDs) > 0 {
		s.fetcher.RefreshFeeds(context.Background(), s.db, s.refresh, importedIDs, s.invalidateBootstrap)
	}

	writeJSON(w, 200, map[string]any{
		"imported": len(importedIDs),
		"existing": existingCount,
		"total":    len(parsed),
		"refresh":  s.refresh.Snapshot(),
	})
}

func (s *Server) handleOpmlExport(w http.ResponseWriter, r *http.Request) {
	feeds, _ := s.db.ListFeeds()
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Disposition", `attachment; filename="subscriptions.opml"`)
	_, _ = w.Write([]byte(ExportOPML(feeds)))
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FeedIDs []int64 `json:"feed_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.fetcher.RefreshFeeds(context.Background(), s.db, s.refresh, body.FeedIDs, s.invalidateBootstrap)
	writeJSON(w, 200, map[string]any{"refresh": s.refresh.Snapshot()})
}

func (s *Server) handleRefreshStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"refresh": s.refresh.Snapshot()})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EngagementSlider *float64 `json:"engagement_slider"`
		PostsPerBlog     *int     `json:"posts_per_blog"`
		FeedOrder        *string  `json:"feed_order"`
		RecencyWeight    *float64 `json:"recency_weight"`
		Serendipity      *float64 `json:"serendipity"`
		MaxPerBlog       *int     `json:"max_per_blog"`
		DiscoveryPerDay  *int     `json:"discovery_per_day"`
		InterestTopics   *string  `json:"interest_topics"`
		Theme            *string  `json:"theme"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if body.EngagementSlider != nil {
		_ = s.db.UpdateSetting("engagement_slider", fmt.Sprintf("%.2f", clamp01(*body.EngagementSlider)))
	}
	if body.PostsPerBlog != nil {
		_ = s.db.UpdateSetting("posts_per_blog", strconv.Itoa(max(1, min(10, *body.PostsPerBlog))))
	}
	if body.FeedOrder != nil {
		if _, err := ParseFeedOrder(*body.FeedOrder); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		_ = s.db.UpdateSetting("feed_order", *body.FeedOrder)
	}
	if body.RecencyWeight != nil {
		_ = s.db.UpdateSetting("recency_weight", fmt.Sprintf("%.2f", clamp01(*body.RecencyWeight)))
	}
	if body.Serendipity != nil {
		v := *body.Serendipity
		if v < 0 {
			v = 0
		} else if v > 0.6 {
			v = 0.6
		}
		_ = s.db.UpdateSetting("serendipity", fmt.Sprintf("%.2f", v))
	}
	if body.MaxPerBlog != nil {
		_ = s.db.UpdateSetting("max_per_blog", strconv.Itoa(max(1, min(5, *body.MaxPerBlog))))
	}
	if body.DiscoveryPerDay != nil {
		_ = s.db.UpdateSetting("discovery_per_day", strconv.Itoa(max(0, min(5, *body.DiscoveryPerDay))))
	}
	if body.InterestTopics != nil {
		_ = s.db.UpdateSetting("interest_topics", strings.TrimSpace(*body.InterestTopics))
	}
	if body.Theme != nil {
		if _, err := ParseTheme(*body.Theme); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		_ = s.db.UpdateSetting("theme", *body.Theme)
	}

	s.invalidateBootstrap()
	settings, _ := s.db.GetSettings()
	writeJSON(w, 200, map[string]any{"settings": settings})
}

func (s *Server) handleMinifluxConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, GetMinifluxConfig(s.db))
}

func (s *Server) handleMinifluxSync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL                string `json:"url"`
		APIKey             string `json:"api_key"`
		SaveConfig         *bool  `json:"save_config"`
		PushReadState      bool   `json:"push_read_state"`
		ImportMissingFeeds bool   `json:"import_missing_feeds"`
		MaxEntries         int    `json:"max_entries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	settings, _ := s.db.GetSettings()
	u := firstNonEmpty(body.URL, settings[SettingMinifluxURL])
	k := firstNonEmpty(body.APIKey, settings[SettingMinifluxAPIKey])
	if u == "" || k == "" {
		writeErr(w, 400, "Miniflux URL and API key are required")
		return
	}
	maxE := body.MaxEntries
	if maxE <= 0 {
		maxE = 2000
	}

	res, err := SyncFromMiniflux(r.Context(), s.db, s.fetcher.Client, u, k, body.ImportMissingFeeds, maxE)
	if err != nil {
		code := 400
		if strings.Contains(err.Error(), "401") {
			code = 401
		}
		writeErr(w, code, "Miniflux sync failed: "+err.Error())
		return
	}

	saveCfg := body.SaveConfig == nil || *body.SaveConfig
	var cfg MinifluxConfig
	if saveCfg {
		cfg = SaveMinifluxConfig(s.db, u, k, body.PushReadState)
	} else {
		cfg = GetMinifluxConfig(s.db)
	}
	s.invalidateBootstrap()
	if res.FeedsImported > 0 {
		s.fetcher.RefreshFeeds(context.Background(), s.db, s.refresh, nil, s.invalidateBootstrap)
	}
	writeJSON(w, 200, map[string]any{"result": res, "config": cfg})
}

func (s *Server) handleMinifluxClear(w http.ResponseWriter, r *http.Request) {
	ClearMinifluxConfig(s.db)
	s.invalidateBootstrap()
	writeJSON(w, 200, map[string]any{"cleared": true})
}

func (s *Server) suggestionsForFeed(feedID int64) []RuleSuggestion {
	posts, _ := s.db.ListPostsForFeed(feedID, 200)
	rules, _ := s.db.ListRules(&feedID)
	dismissed, _ := s.db.ListDismissedSuggestions(feedID)
	return SuggestRulesForFeed(feedID, posts, rules, dismissed)
}

// -----------------------------------------------------------------------------
// HTTP Helpers & Gzip Middleware
// -----------------------------------------------------------------------------

func parseID(r *http.Request) (int64, bool) {
	v, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return v, err == nil && v > 0
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz *gzip.Writer
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	return g.gz.Write(b)
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip compression for binary/streaming endpoints
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") ||
			strings.HasSuffix(r.URL.Path, "/audio") ||
			strings.HasSuffix(r.URL.Path, "/icon") ||
			strings.HasSuffix(r.URL.Path, ".png") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer gz.Close()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, gz: gz}, r)
	})
}

// DefaultServerTimeout is a helper for graceful shutdown.
const DefaultShutdownTimeout = 5 * time.Second
