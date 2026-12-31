package reader

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BuildVersion is injected at release build time via:
//
//	-ldflags="-X calm-reader/internal/reader.BuildVersion=v0.1.0"
//
// When left as "dev", /sw.js automatically suffixes a short hash of the embedded static assets.
var BuildVersion = "dev"

type Server struct {
	sysDB            *SystemDB
	spaces           *SpaceManager
	discoveryDB      *DB
	discoveryRefresh *RefreshMachine
	fetcher          *Fetcher
	audio            *AudioManager
	staticFS         fs.FS
	shellVersion     string
	allowSignup      bool
}

func NewServer(
	sysDB *SystemDB,
	spaces *SpaceManager,
	discoveryDB *DB,
	fetcher *Fetcher,
	audio *AudioManager,
	staticFS fs.FS,
) *Server {
	discoveryDB.poolMetrics = sysDB.analytics
	s := &Server{
		sysDB:            sysDB,
		spaces:           spaces,
		discoveryDB:      discoveryDB,
		discoveryRefresh: NewRefreshMachine(),
		fetcher:          fetcher,
		audio:            audio,
		staticFS:         staticFS,
		shellVersion:     computeShellVersion(staticFS),
		allowSignup:      true,
	}
	sysDB.startRetention(s)
	s.startPoolSync()
	return s
}

func computeShellVersion(staticFS fs.FS) string {
	if BuildVersion != "" && BuildVersion != "dev" {
		return BuildVersion
	}
	h := sha256.New()
	for _, name := range []string{"index.html", "styles.css", "app.js", "manifest.webmanifest"} {
		if data, err := fs.ReadFile(staticFS, name); err == nil {
			h.Write(data)
		}
	}
	return "dev-" + hex.EncodeToString(h.Sum(nil))[:8]
}

func (s *Server) SetAllowSignup(allow bool) {
	s.allowSignup = allow
}

// Handler builds the standard library net/http router with auth and gzip compression.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Embedded PWA assets (always public so login screen renders)
	mux.HandleFunc("GET /{$}", s.serveStaticFile("index.html", "text/html; charset=utf-8", ""))
	mux.HandleFunc("GET /manifest.webmanifest", s.serveStaticFile("manifest.webmanifest", "application/manifest+json", ""))
	mux.HandleFunc("GET /sw.js", s.serveStaticFile("sw.js", "application/javascript", "/"))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(s.staticFS))))

	// API documentation (plain HTML for humans, plaintext for agents)
	mux.HandleFunc("GET /docs/api", s.serveStaticFile("docs/api.html", "text/html; charset=utf-8", ""))
	mux.HandleFunc("GET /docs/api.txt", s.serveStaticFile("docs/api.txt", "text/plain; charset=utf-8", ""))

	// Authentication
	mux.HandleFunc("GET /api/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	// Account & Admin User Management
	mux.HandleFunc("GET /api/account/export-db", s.withUser(s.handleExportUserDB))
	mux.HandleFunc("GET /api/account/tokens", s.withUser(s.handleListTokens))
	mux.HandleFunc("POST /api/account/tokens", s.withUser(s.handleCreateToken))
	mux.HandleFunc("DELETE /api/account/tokens/{id}", s.withUser(s.handleDeleteToken))
	mux.HandleFunc("GET /api/admin/users", s.withAdmin(s.handleAdminListUsers))
	mux.HandleFunc("POST /api/admin/users", s.withAdmin(s.handleAdminCreateUser))
	mux.HandleFunc("POST /api/admin/users/{id}/password", s.withAdmin(s.handleAdminResetPassword))
	mux.HandleFunc("DELETE /api/admin/users/{id}", s.withAdmin(s.handleAdminDeleteUser))

	// MCP Streamable HTTP Endpoint (Bearer token auth)
	mux.HandleFunc("POST /mcp", s.handleMCP)

	// Bootstrap & Offline Text Bundle
	mux.HandleFunc("GET /api/bootstrap", s.withUser(s.handleBootstrap))
	mux.HandleFunc("GET /api/offline/text-bundle", s.withUser(s.handleOfflineTextBundle))

	// Individual Views
	mux.HandleFunc("GET /api/views/menu", s.withUser(s.handleMenuView))
	mux.HandleFunc("GET /api/views/saved", s.withUser(s.handleSavedView))
	mux.HandleFunc("GET /api/views/shelf", s.withUser(s.handleShelfView))
	mux.HandleFunc("GET /api/views/chefs-choice", s.withUser(s.handleChefsChoiceView))
	mux.HandleFunc("GET /api/algorithm", s.withUser(s.handleAlgorithm))
	mux.HandleFunc("POST /api/algorithm/outcome", s.withUser(s.handleOutcome))
	mux.HandleFunc("PATCH /api/algorithm/learning", s.withUser(s.handleLearning))
	mux.HandleFunc("POST /api/algorithm/preview", s.withUser(s.handleRankPreview))
	mux.HandleFunc("POST /api/algorithm/sample", s.withUser(s.handleRankSample))
	mux.HandleFunc("POST /api/admin/system-health", s.withAdmin(s.handleSystemHealth))
	mux.HandleFunc("POST /api/admin/algorithm-health", s.withAdmin(s.handleRankHealth))

	// Per-User Feeds & Rules
	mux.HandleFunc("GET /api/feeds", s.withUser(s.handleListFeeds))
	mux.HandleFunc("POST /api/feeds", s.withUser(s.handleAddFeed))
	mux.HandleFunc("GET /api/feeds/{id}", s.withUser(s.handleFeedDetail))
	mux.HandleFunc("GET /api/feeds/{id}/icon", s.withUser(s.handleFeedIcon))
	mux.HandleFunc("PATCH /api/feeds/{id}", s.withUser(s.handleUpdateFeed))
	mux.HandleFunc("DELETE /api/feeds/{id}", s.withUser(s.handleDeleteFeed))
	mux.HandleFunc("POST /api/feeds/{id}/rules", s.withUser(s.handleCreateRule))
	mux.HandleFunc("DELETE /api/rules/{id}", s.withUser(s.handleDeleteRule))
	mux.HandleFunc("POST /api/feeds/{id}/suggestions/dismiss", s.withUser(s.handleDismissSuggestion))

	// Shared Discovery Pool Routes (discovery.db + per-user feedback)
	mux.HandleFunc("POST /api/discovery/substack-recs", s.withUser(s.handleImportSubstackRecs))
	mux.HandleFunc("DELETE /api/discovery/pools/{id}", s.withUser(s.handleDeleteDiscoveryPool))
	mux.HandleFunc("GET /api/discovery/feeds/{id}/icon", s.withUser(s.handleDiscoveryFeedIcon))
	mux.HandleFunc("GET /api/discovery/posts/{id}", s.withUser(s.handleGetDiscoveryPost))
	mux.HandleFunc("POST /api/discovery/posts/{id}/dismiss", s.withUser(s.handleDismissDiscoveryPost))
	mux.HandleFunc("POST /api/discovery/posts/{id}/save", s.withUser(s.handleSaveDiscoveryPost))
	mux.HandleFunc("PATCH /api/discovery/posts/{id}/rating", s.withUser(s.handleRateDiscoveryPost))
	mux.HandleFunc("POST /api/discovery/posts/{id}/fetch-full", s.withUser(s.handleFetchFullDiscoveryPost))

	// Per-User Posts & Audio
	mux.HandleFunc("GET /api/posts/{id}", s.withUser(s.handleGetPost))
	mux.HandleFunc("PATCH /api/posts/{id}/reading", s.withUser(s.handlePostReading))
	mux.HandleFunc("PATCH /api/posts/{id}/rating", s.withUser(s.handlePostRating))
	mux.HandleFunc("POST /api/posts/{id}/dismiss", s.withUser(s.handlePostDismiss))
	mux.HandleFunc("POST /api/posts/{id}/save", s.withUser(s.handlePostSave))
	mux.HandleFunc("PATCH /api/posts/{id}/tags", s.withUser(s.handlePostTags))
	mux.HandleFunc("POST /api/posts/{id}/fetch-full", s.withUser(s.handlePostFetchFull))
	mux.HandleFunc("GET /api/posts/{id}/audio", s.withUser(s.handlePostAudio))

	// Search, OPML/Substack, Refresh, Settings, Miniflux
	mux.HandleFunc("GET /api/search", s.withUser(s.handleSearch))
	mux.HandleFunc("POST /api/opml/import", s.withUser(s.handleOpmlImport))
	mux.HandleFunc("GET /api/opml/export", s.withUser(s.handleOpmlExport))
	mux.HandleFunc("POST /api/refresh", s.withUser(s.handleRefresh))
	mux.HandleFunc("GET /api/refresh/status", s.withUser(s.handleRefreshStatus))
	mux.HandleFunc("PATCH /api/settings", s.withUser(s.handleUpdateSettings))
	mux.HandleFunc("GET /api/miniflux/config", s.withUser(s.handleMinifluxConfig))
	mux.HandleFunc("POST /api/miniflux/sync", s.withUser(s.handleMinifluxSync))
	mux.HandleFunc("DELETE /api/miniflux/config", s.withUser(s.handleMinifluxClear))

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
			data = bytes.ReplaceAll(data, []byte("__VERSION__"), []byte(s.shellVersion))
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Service-Worker-Allowed", swAllowed)
		}
		_, _ = w.Write(data)
	}
}

// -----------------------------------------------------------------------------
// Auth Middleware & Handlers
// -----------------------------------------------------------------------------

type userHandler func(w http.ResponseWriter, r *http.Request, sp *UserSpace)

func (s *Server) authenticateRequest(r *http.Request) (*User, TokenScope, error) {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		raw := strings.TrimSpace(auth[7:])
		return s.sysDB.LookupAPIToken(raw)
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, "", nil
	}
	u, err := s.sysDB.LookupSession(c.Value)
	return u, ScopeReadWrite, err
}

func (s *Server) currentUser(r *http.Request) (*User, error) {
	u, _, err := s.authenticateRequest(r)
	return u, err
}

func (s *Server) withUser(fn userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, scope, err := s.authenticateRequest(r)
		if err != nil || u == nil {
			writeErr(w, http.StatusUnauthorized, "Authentication required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !scope.CanWrite() {
			writeErr(w, http.StatusForbidden, "This API token has read-only scope")
			return
		}
		sp, err := s.spaces.Get(*u)
		if err != nil {
			writeErr(w, 500, "Could not open user database: "+err.Error())
			return
		}
		fn(w, r, sp)
	}
}

func (s *Server) withAdmin(fn userHandler) http.HandlerFunc {
	return s.withUser(func(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
		if sp.User.Role != RoleAdmin {
			writeErr(w, http.StatusForbidden, "Admin access required")
			return
		}
		fn(w, r, sp)
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	u, err := s.currentUser(r)
	if err != nil || u == nil {
		writeJSON(w, 200, map[string]any{"authenticated": false, "allow_signup": s.allowSignup})
		return
	}
	writeJSON(w, 200, map[string]any{"authenticated": true, "user": u, "allow_signup": s.allowSignup})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.allowSignup {
		writeErr(w, http.StatusForbidden, "Account registration is disabled on this server")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	u, err := s.sysDB.CreateUser(body.Username, body.Password, RoleMember)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	tok, exp, err := s.sysDB.CreateSession(u.ID)
	if err != nil {
		writeErr(w, 500, "could not create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tok,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, 200, map[string]any{"authenticated": true, "user": u})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	u, err := s.sysDB.Authenticate(body.Username, body.Password)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	tok, exp, err := s.sysDB.CreateSession(u.ID)
	if err != nil {
		writeErr(w, 500, "could not create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tok,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, 200, map[string]any{"authenticated": true, "user": u})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		_ = s.sysDB.DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, 200, map[string]any{"logged_out": true})
}

// -----------------------------------------------------------------------------
// Portable SQLite Export & Admin User Management
// -----------------------------------------------------------------------------

func (s *Server) handleExportUserDB(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	tmpFile := filepath.Join(os.TempDir(), fmt.Sprintf("calm-export-%d-%d.db", sp.User.ID, time.Now().UnixNano()))
	defer os.Remove(tmpFile)

	if err := sp.DB.ExportSnapshot(tmpFile); err != nil {
		writeErr(w, 500, "Could not export database: "+err.Error())
		return
	}
	f, err := os.Open(tmpFile)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/x-sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-calm-reader.db"`, sp.User.Username))
	_, _ = io.Copy(w, f)
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	tokens, err := s.sysDB.ListAPITokens(sp.User.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"tokens": tokens})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var body struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if body.Scope == "" {
		body.Scope = string(ScopeRead)
	}
	scope, err := ParseTokenScope(body.Scope)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	tok, raw, err := s.sysDB.CreateAPIToken(sp.User.ID, body.Name, scope)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"token": tok, "secret": raw})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid token id")
		return
	}
	deleted, err := s.sysDB.DeleteAPIToken(sp.User.ID, id)
	if err != nil || !deleted {
		writeErr(w, 404, "Token not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	users, err := s.sysDB.ListUsers()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"users": users})
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	role := RoleMember
	if body.Role != "" {
		parsed, err := ParseUserRole(body.Role)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		role = parsed
	}
	u, err := s.sysDB.CreateUser(body.Username, body.Password, role)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"user": u})
}

func (s *Server) handleAdminResetPassword(w http.ResponseWriter, r *http.Request, _ *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid user id")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if err := s.sysDB.ResetUserPassword(id, body.Password); err != nil {
		status := 400
		if strings.Contains(err.Error(), "not found") {
			status = 404
		}
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"reset": true})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid user id")
		return
	}
	if id == sp.User.ID {
		writeErr(w, 400, "Cannot delete your own active admin account")
		return
	}
	s.spaces.CloseUser(id)
	deleted, err := s.sysDB.DeleteUser(id)
	if err != nil || !deleted {
		writeErr(w, 404, "User not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true})
}

// -----------------------------------------------------------------------------
// Bootstrap & Offline Bundle (Per-User Cached + Shared Discovery DB)
// -----------------------------------------------------------------------------

type rankingInput struct {
	settings   map[string]string
	feeds      []Feed
	posts      []Post
	byFeed     map[int64][]Post
	rules      map[int64][]FilterRule
	feedback   map[string]DiscoveryFeedback
	cfg        AlgorithmConfig
	classifier *ContentClassifier
	training   []Post
}

func loadRankingInput(sp *UserSpace) (*rankingInput, error) {
	settings, err := sp.DB.GetSettings()
	if err != nil {
		return nil, err
	}
	feeds, err := sp.DB.ListFeeds()
	if err != nil {
		return nil, err
	}
	allPosts, err := sp.DB.ListAllPostsMeta(3000)
	if err != nil {
		return nil, err
	}
	rules, err := sp.DB.ListRules(nil)
	if err != nil {
		return nil, err
	}
	feedback, _ := sp.DB.ListDiscoveryFeedback()

	// Include user's dismissed shared-discovery posts as negative training examples
	trainingPosts, err := sp.DB.trainingHistory(allPosts, settings)
	if err != nil {
		return nil, err
	}
	for _, fb := range feedback {
		if fb.Status == "dismissed" && (settings["profile_reset"] == "" || fb.createdAt > settings["profile_reset"]) {
			trainingPosts = append(trainingPosts, Post{
				votedAt: fb.createdAt,
				Title:   fb.Title,
				Summary: fb.Summary,
				State:   PostDismissed,
				Rating:  -1,
			})
		}
	}

	postsByFeed := map[int64][]Post{}
	for _, p := range allPosts {
		postsByFeed[p.FeedID] = append(postsByFeed[p.FeedID], p)
	}
	rulesByFeed := map[int64][]FilterRule{}
	for _, r := range rules {
		rulesByFeed[r.FeedID] = append(rulesByFeed[r.FeedID], r)
	}

	// Exclude the exact saved/rated story, not the entire Discovery host.
	if feedback == nil {
		feedback = make(map[string]DiscoveryFeedback)
	}
	for _, feed := range feeds {
		if !strings.HasPrefix(feed.FeedURL, "discovery://") {
			continue
		}
		for _, p := range postsByFeed[feed.ID] {
			if p.URL != "" && (p.SavedAt != nil || p.Rating != 0) {
				feedback[strings.ToLower(strings.TrimSpace(p.URL))] = DiscoveryFeedback{Status: "opened"}
			}
		}
	}

	cfg := AlgorithmConfig{
		EngagementSlider: parseFloatSetting(settings, "engagement_slider", 0.55),
		RecencyWeight:    parseFloatSetting(settings, "recency_weight", 0.45),
		Serendipity:      parseFloatSetting(settings, "serendipity", 0.35),
		NoSession:        settings["learn_session"] != "true" || settings["learn_reading"] != "true",
		Semantics:        settings["local_semantics"] == "true",
		MaxPerBlog:       parseIntSetting(settings, "max_per_blog", 2),
		DiscoveryPerDay:  parseIntSetting(settings, "discovery_per_day", 2),
		InterestTopics:   settings["interest_topics"],
	}

	if settings["learn_reading"] != "true" {
		cfg.EngagementSlider = 0
	}
	now := time.Now().UTC()
	cfg.Policy, err = sp.DB.policy(settings, cfg, now)
	if err != nil {
		return nil, err
	}
	clf := NewContentClassifier().fitProfile(trainingPosts, cfg, now)
	return &rankingInput{settings, feeds, allPosts, postsByFeed, rulesByFeed, feedback, cfg, clf, trainingPosts}, nil
}

func (s *Server) assembleBootstrap(sp *UserSpace) (map[string]any, []int64, error) {
	if err := sp.DB.pruneLearning(time.Now()); err != nil {
		return nil, nil, err
	}
	input, err := loadRankingInput(sp)
	if err != nil {
		return nil, nil, err
	}
	settings, feeds, allPosts := input.settings, input.feeds, input.posts
	postsByFeed, rulesByFeed := input.byFeed, input.rules
	cfg, clf := input.cfg, input.classifier
	postsPerBlog := max(1, min(10, parseIntSetting(settings, "posts_per_blog", 3)))
	menu := BuildMenuView(feeds, postsByFeed, rulesByFeed, postsPerBlog, true, clf)
	chrono := map[string][]Post{
		"pinned":  flattenChrono(menu.Pinned),
		"regular": flattenChrono(menu.Regular),
		"quiet":   flattenChrono(menu.Quiet),
	}
	continueReading, _ := sp.DB.ListContinueReading(8)
	rankStart := time.Now()
	picks := BuildChefsChoice(feeds, allPosts, rulesByFeed, cfg, clf, 20)
	s.sysDB.analytics.observe("garden_rank", rankStart, false, 0)
	shownIDs := map[int64]bool{}
	for _, p := range picks {
		shownIDs[p.ID] = true
	}
	prolificGroups := BuildProlificGroups(feeds, allPosts, rulesByFeed, shownIDs, clf)

	// Shared Discovery Pools from data/discovery.db personalized by THIS user's classifier
	allPoolFeeds, _ := s.discoveryDB.ListFeeds()
	scope := DiscoveryScope(settings["discovery_scope"])
	activePoolFeeds := allPoolFeeds
	if scope == DiscoveryScopeMine {
		activePoolFeeds = []Feed{}
		for _, pf := range allPoolFeeds {
			if strings.EqualFold(pf.AddedBy, sp.User.Username) {
				activePoolFeeds = append(activePoolFeeds, pf)
			}
		}
	}
	poolPosts, _ := s.discoveryDB.ListAllPostsMeta(2000)
	now := time.Now().UTC()
	discoveryPosts, err := sp.DB.dailyDiscovery(now, input, activePoolFeeds, poolPosts, picks)
	if err != nil {
		return nil, nil, err
	}
	sp.prepareSlate(picks, discoveryPosts, settings, now)

	savedPosts, _ := sp.DB.ListSavedPosts(500)
	shelfBuckets := BuildShelfView(feeds, postsByFeed)

	feedsWithCounts := make([]Feed, len(feeds))
	for i, f := range feeds {
		f.RuleCount = len(rulesByFeed[f.ID])
		feedsWithCounts[i] = f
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
		"user":             sp.User,
		"chronological":    chrono,
		"continue_reading": continueReading,
		"chefs_choice": map[string]any{
			"version":           rankingVersion,
			"posts":             picks,
			"discovery_posts":   discoveryPosts,
			"prolific_groups":   prolificGroups,
			"engagement_slider": cfg.EngagementSlider,
		},
		"saved":            savedPosts,
		"shelf":            shelfBuckets,
		"feeds":            feedsWithCounts,
		"pool_feeds":       allPoolFeeds,
		"learned_topics":   clf.TopLearnedTopics(15),
		"miniflux":         GetMinifluxConfig(sp.DB),
		"ytdlp":            s.audio.Status(),
		"settings":         settings,
		"refresh":          sp.Refresh.Snapshot(),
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

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	start := time.Now()
	now := start.UTC()
	sp.cacheMu.RLock()
	cached, at, revision := sp.bootstrapJSON, sp.bootstrapAt, sp.cacheRevision
	sp.cacheMu.RUnlock()
	if !sp.Refresh.Snapshot().Running && !s.discoveryRefresh.Snapshot().Running {
		if len(cached) > 0 && now.Sub(at) < 15*time.Minute && at.YearDay() == now.YearDay() {
			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write(cached)
			s.sysDB.analytics.observe("bootstrap_cache", start, err != nil, 0)
			return
		}
	}

	failed := true
	defer func() { s.sysDB.analytics.observe("bootstrap_build", start, failed, 0) }()
	snap, ids, err := s.assembleBootstrap(sp)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !sp.Refresh.Snapshot().Running && !s.discoveryRefresh.Snapshot().Running {
		sp.cacheMu.Lock()
		if sp.cacheRevision == revision {
			sp.bootstrapAt = now
			sp.bootstrapJSON = raw
			sp.bootstrapIDs = ids
		}
		sp.cacheMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(raw)
	failed = err != nil
}

func (s *Server) handleOfflineTextBundle(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	rawIDs := strings.TrimSpace(r.URL.Query().Get("ids"))
	var ids []int64
	if rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			if v, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
				ids = append(ids, v)
			}
		}
	} else {
		sp.cacheMu.RLock()
		ids = sp.bootstrapIDs
		sp.cacheMu.RUnlock()
		if len(ids) == 0 {
			_, ids, _ = s.assembleBootstrap(sp)
		}
	}
	posts, err := sp.DB.GetPostsByIDs(ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"posts": posts, "count": len(posts)})
}

// -----------------------------------------------------------------------------
// Individual View Endpoints
// -----------------------------------------------------------------------------

func (s *Server) handleMenuView(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	input, err := loadRankingInput(sp)
	if err != nil {
		writeErr(w, 500, "Could not load menu")
		return
	}
	feeds, settings := input.feeds, input.settings
	menu := BuildMenuView(feeds, input.byFeed, input.rules, max(1, min(10, parseIntSetting(settings, "posts_per_blog", 3))), true, input.classifier)
	cont, _ := sp.DB.ListContinueReading(8)
	writeJSON(w, 200, map[string]any{
		"pinned":           menu.Pinned,
		"regular":          menu.Regular,
		"quiet":            menu.Quiet,
		"continue_reading": cont,
		"settings":         settings,
		"refresh":          sp.Refresh.Snapshot(),
		"total_feeds":      len(feeds),
	})
}

func (s *Server) handleSavedView(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	saved, _ := sp.DB.ListSavedPosts(500)
	feeds, _ := sp.DB.ListFeeds()
	writeJSON(w, 200, map[string]any{"posts": saved, "refresh": sp.Refresh.Snapshot(), "total_feeds": len(feeds)})
}

func (s *Server) handleShelfView(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	feeds, _ := sp.DB.ListFeeds()
	allPosts, _ := sp.DB.ListAllPostsMeta(3000)
	postsByFeed := map[int64][]Post{}
	for _, p := range allPosts {
		postsByFeed[p.FeedID] = append(postsByFeed[p.FeedID], p)
	}
	settings, _ := sp.DB.GetSettings()
	writeJSON(w, 200, map[string]any{
		"buckets":     BuildShelfView(feeds, postsByFeed),
		"settings":    settings,
		"refresh":     sp.Refresh.Snapshot(),
		"total_feeds": len(feeds),
	})
}

func (s *Server) handleChefsChoiceView(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	snap, _, err := s.assembleBootstrap(sp)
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

func (s *Server) handleAlgorithm(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	snap, _, err := s.assembleBootstrap(sp)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"user":           snap["user"],
		"settings":       snap["settings"],
		"learned_topics": snap["learned_topics"],
		"pool_feeds":     snap["pool_feeds"],
		"ytdlp":          snap["ytdlp"],
		"total_feeds":    snap["total_feeds"],
	})
}

// -----------------------------------------------------------------------------
// Feeds & Rules Handlers (level == "pool" routes to shared discovery.db!)
// -----------------------------------------------------------------------------

func (s *Server) handleListFeeds(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	feeds, _ := sp.DB.ListFeeds()
	rules, _ := sp.DB.ListRules(nil)
	counts := map[int64]int{}
	for _, ru := range rules {
		counts[ru.FeedID]++
	}
	for i := range feeds {
		feeds[i].RuleCount = counts[feeds[i].ID]
	}
	writeJSON(w, 200, map[string]any{"feeds": feeds, "refresh": sp.Refresh.Snapshot()})
}

func (s *Server) handleAddFeed(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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

	targetDB := sp.DB
	if lvl.IsDiscoveryPool() {
		targetDB = s.discoveryDB
	}

	feed, created, err := targetDB.UpsertFeed(feedURL, title, "", "", "", lvl)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if lvl.IsDiscoveryPool() && created {
		_ = targetDB.SetFeedAddedBy(feed.ID, sp.User.Username)
	}
	newCount, fetchErr := s.fetcher.FetchSingleFeed(r.Context(), targetDB, feed)

	if lvl.IsDiscoveryPool() {
		s.spaces.InvalidateAllBootstraps()
	} else {
		sp.InvalidateBootstrap()
	}

	updated, _ := targetDB.GetFeed(feed.ID)
	if updated == nil {
		updated = &feed
	}
	fetchStatus := map[string]any{"status": "ok", "new_posts": newCount}
	if fetchErr != nil {
		fetchStatus = map[string]any{"status": "error", "error": fetchErr.Error(), "new_posts": 0}
	}
	writeJSON(w, 200, map[string]any{"feed": updated, "created": created, "fetch": fetchStatus})
}

func (s *Server) handleFeedDetail(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	feed, err := sp.DB.GetFeed(id)
	if err != nil || feed == nil {
		writeErr(w, 404, "Feed not found")
		return
	}
	rules, _ := sp.DB.ListRules(&id)
	posts, _ := sp.DB.ListPostsForFeed(id, 250)
	for i := range posts {
		posts[i].MatchedRules = EvaluateRules(posts[i], rules)
	}
	dismissed, _ := sp.DB.ListDismissedSuggestions(id)
	suggestions := SuggestRulesForFeed(id, posts, rules, dismissed)
	writeJSON(w, 200, map[string]any{"feed": feed, "posts": posts, "rules": rules, "suggestions": suggestions})
}

func (s *Server) handleFeedIcon(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	s.serveFeedIconFromDB(w, r, sp.DB)
}

func (s *Server) handleDiscoveryFeedIcon(w http.ResponseWriter, r *http.Request, _ *UserSpace) {
	s.serveFeedIconFromDB(w, r, s.discoveryDB)
}

func (s *Server) serveFeedIconFromDB(w http.ResponseWriter, r *http.Request, db *DB) {
	id, ok := parseID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	feed, err := db.GetFeed(id)
	if err != nil || feed == nil {
		http.NotFound(w, r)
		return
	}
	data, mime, _ := db.GetFeedIcon(id)
	if mime == "" {
		data, mime = s.fetcher.FetchFavicon(r.Context(), feed.SiteURL, feed.FeedURL, "")
		if mime == "" {
			mime = "none"
		}
		_ = db.SetFeedIcon(id, data, mime)
	}
	if len(data) == 0 || mime == "none" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (s *Server) handleUpdateFeed(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	feed, err := sp.DB.GetFeed(id)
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
		feed, err = sp.DB.UpdateFeedLevel(id, lvl)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if body.Tags != nil {
		feed, err = sp.DB.UpdateFeedTags(id, body.Tags)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"feed": feed})
}

func (s *Server) handleDeleteFeed(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	deleted, err := sp.DB.DeleteFeed(id)
	if err != nil || !deleted {
		writeErr(w, 404, "Feed not found")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) handleDeleteDiscoveryPool(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid pool id")
		return
	}
	pf, err := s.discoveryDB.GetFeed(id)
	if err != nil || pf == nil {
		writeErr(w, 404, "Discovery pool not found")
		return
	}
	if pf.IsSyncedPool() || (sp.User.Role != RoleAdmin && pf.AddedBy != "" && !strings.EqualFold(pf.AddedBy, sp.User.Username)) {
		writeErr(w, http.StatusForbidden, "Only the pool's contributor or an admin can remove this shared pool")
		return
	}
	deleted, err := s.discoveryDB.DeleteFeed(id)
	if err != nil || !deleted {
		writeErr(w, 404, "Discovery pool not found")
		return
	}
	s.spaces.InvalidateAllBootstraps()
	writeJSON(w, 200, map[string]any{"deleted": true})
}

// handleImportSubstackRecs scans the user's subscribed feeds for Substack publications
// that have public writer-to-writer recommendations and adds them as shared Discovery Pools.
func (s *Server) handleImportSubstackRecs(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	feeds, _ := sp.DB.ListFeeds()
	added := []string{}
	checked := 0
	var addedIDs []int64

	for _, f := range feeds {
		if f.Level.IsDiscoveryPool() {
			continue
		}
		target := firstNonEmpty(f.SiteURL, f.FeedURL)
		host := extractHost(target)
		if host == "" {
			continue
		}
		// Check *.substack.com feeds and custom-domain feeds that look like Substack (/feed)
		isLikelySubstack := strings.Contains(strings.ToLower(f.FeedURL), "substack.com") ||
			strings.HasSuffix(strings.ToLower(strings.TrimRight(f.FeedURL, "/")), "/feed")
		if !isLikelySubstack {
			continue
		}
		checked++
		recs, err := s.fetcher.FetchSubstackRecommendations(r.Context(), "https://"+host)
		if err != nil || len(recs) == 0 {
			continue
		}
		poolURL := SubstackRecsPrefix + host
		poolTitle := "Recs by " + f.Title
		pf, created, err := s.discoveryDB.UpsertFeed(poolURL, poolTitle, "https://"+host, "", "Substack Recs", LevelPool)
		if err == nil && created {
			_ = s.discoveryDB.SetFeedAddedBy(pf.ID, sp.User.Username)
			added = append(added, poolTitle)
			addedIDs = append(addedIDs, pf.ID)
		}
	}

	if len(addedIDs) > 0 {
		s.fetcher.RefreshFeeds(context.Background(), s.discoveryDB, s.discoveryRefresh, addedIDs, s.spaces.InvalidateAllBootstraps)
		s.spaces.InvalidateAllBootstraps()
	}

	writeJSON(w, 200, map[string]any{
		"checked": checked,
		"added":   len(added),
		"pools":   added,
	})
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid feed id")
		return
	}
	if feed, _ := sp.DB.GetFeed(id); feed == nil {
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
	rule, err := sp.DB.AddRule(id, body.Field, body.Operator, body.Value)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"rule": rule})
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid rule id")
		return
	}
	deleted, err := sp.DB.DeleteRule(id)
	if err != nil || !deleted {
		writeErr(w, 404, "Rule not found")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) handleDismissSuggestion(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	_ = sp.DB.DismissSuggestion(id, body.Signature)
	writeJSON(w, 200, map[string]any{"dismissed": true})
}

// -----------------------------------------------------------------------------
// Shared Discovery Post Handlers (reads from discovery.db, writes per-user state)
// -----------------------------------------------------------------------------

func (s *Server) handleGetDiscoveryPost(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := s.discoveryDB.GetPost(id)
	if err != nil || post == nil {
		writeErr(w, 404, "Discovery post not found")
		return
	}
	post.IsDiscovery = true
	post.DiscoverySource = post.FeedTitle
	personal, err := sp.DB.discoveryCopy(post, false)
	if err != nil {
		writeErr(w, 500, "Could not load Discovery feedback")
		return
	}
	if personal != nil {
		post.Rating, post.SavedAt = personal.Rating, personal.SavedAt
	}
	_ = sp.DB.SetDiscoveryFeedback(post.URL, "opened", post.Title, post.Summary)
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": []RuleSuggestion{}})
}

func (s *Server) handleDismissDiscoveryPost(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := s.discoveryDB.GetPost(id)
	if err != nil || post == nil {
		writeErr(w, 404, "Discovery post not found")
		return
	}
	dismissed := true
	var body struct {
		Dismissed *bool `json:"dismissed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Dismissed != nil {
		dismissed = *body.Dismissed
	}
	status := ""
	if dismissed {
		status = "dismissed"
	}
	_ = sp.DB.SetDiscoveryFeedback(post.URL, status, post.Title, post.Summary)
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": []RuleSuggestion{}})
}

func (s *Server) handleSaveDiscoveryPost(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	body := struct {
		Saved bool `json:"saved"`
	}{Saved: true}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, 400, "invalid JSON")
		return
	}
	s.updateDiscoveryPost(w, r, sp, func(id int64) (*Post, error) {
		return sp.DB.SetPostSaved(id, body.Saved)
	})
}

func (s *Server) handleRateDiscoveryPost(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var body struct {
		Rating *int `json:"rating"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Rating == nil || *body.Rating < -1 || *body.Rating > 1 {
		writeErr(w, 400, "Expected a rating of -1, 0 or 1")
		return
	}
	s.updateDiscoveryPost(w, r, sp, func(id int64) (*Post, error) {
		return sp.DB.SetPostRating(id, *body.Rating)
	})
}

func (s *Server) updateDiscoveryPost(w http.ResponseWriter, r *http.Request, sp *UserSpace, update func(int64) (*Post, error)) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	dp, err := s.discoveryDB.GetPost(id)
	if err != nil || dp == nil {
		writeErr(w, 404, "Discovery post not found")
		return
	}
	personal, err := sp.DB.discoveryCopy(dp, true)
	if err != nil || personal == nil {
		writeErr(w, 500, "Could not copy Discovery post")
		return
	}
	post, err := update(personal.ID)
	if err != nil || post == nil {
		writeErr(w, 500, "Could not update Discovery post")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handleFetchFullDiscoveryPost(w http.ResponseWriter, r *http.Request, _ *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := s.discoveryDB.GetPost(id)
	if err != nil || post == nil {
		writeErr(w, 404, "Discovery post not found")
		return
	}
	cleanHTML, summary, wc, err := s.fetcher.FetchFullArticle(r.Context(), post.URL)
	if err != nil {
		writeErr(w, 502, "Could not fetch full article: "+err.Error())
		return
	}
	if wc > post.WordCount {
		updated, _ := s.discoveryDB.UpdatePostContent(id, cleanHTML, summary, wc)
		if updated != nil {
			updated.IsDiscovery = true
			updated.DiscoverySource = updated.FeedTitle
			writeJSON(w, 200, map[string]any{"post": updated, "fetched": true})
			return
		}
	}
	post.IsDiscovery = true
	post.DiscoverySource = post.FeedTitle
	writeJSON(w, 200, map[string]any{"post": post, "fetched": false})
}

// -----------------------------------------------------------------------------
// Per-User Posts & Audio Handlers
// -----------------------------------------------------------------------------

func (s *Server) handleGetPost(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := sp.DB.TransitionPostReading(id, true, nil, 0)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	sp.InvalidateBootstrap()
	if post.MinifluxEntryID != nil {
		go PushReadStatusToMiniflux(sp.DB, s.fetcher.Client, *post.MinifluxEntryID, "read")
	}
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": suggestionsForFeed(sp.DB, post.FeedID)})
}

func (s *Server) handlePostReading(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	post, err := sp.DB.TransitionPostReading(id, false, body.ReadProgress, body.AddSeconds)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostRating(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	post, err := sp.DB.SetPostRating(id, body.Rating)
	if err != nil || post == nil {
		writeErr(w, 400, "Could not update rating")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": suggestionsForFeed(sp.DB, post.FeedID)})
}

func (s *Server) handlePostDismiss(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	post, err := sp.DB.TransitionPostDismiss(id, dismissed)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	sp.InvalidateBootstrap()
	if post.MinifluxEntryID != nil {
		status := "unread"
		if dismissed {
			status = "read"
		}
		go PushReadStatusToMiniflux(sp.DB, s.fetcher.Client, *post.MinifluxEntryID, status)
	}
	writeJSON(w, 200, map[string]any{"post": post, "suggestions": suggestionsForFeed(sp.DB, post.FeedID)})
}

func (s *Server) handlePostSave(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	post, err := sp.DB.SetPostSaved(id, saved)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	sp.InvalidateBootstrap()
	if post.MinifluxEntryID != nil {
		go PushSavedStatusToMiniflux(sp.DB, s.fetcher.Client, *post.MinifluxEntryID, saved)
	}
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostTags(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	post, err := sp.DB.UpdatePostTags(id, body.Tags)
	if err != nil || post == nil {
		writeErr(w, 404, "Post not found")
		return
	}
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"post": post})
}

func (s *Server) handlePostFetchFull(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		writeErr(w, 400, "invalid post id")
		return
	}
	post, err := sp.DB.GetPost(id)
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
		updated, _ := sp.DB.UpdatePostContent(id, cleanHTML, summary, wc)
		sp.InvalidateBootstrap()
		if updated != nil {
			post = updated
		}
		writeJSON(w, 200, map[string]any{"post": post, "fetched": true})
		return
	}
	writeJSON(w, 200, map[string]any{"post": post, "fetched": false})
}

func (s *Server) handlePostAudio(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	id, ok := parseID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	post, err := sp.DB.GetPost(id)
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

	proxyClient := &http.Client{Timeout: 0}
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

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	feeds, posts, err := sp.DB.Search(r.URL.Query().Get("q"), 20)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"feeds": feeds, "posts": posts})
}

func (s *Server) handleOpmlImport(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
		f, created, err := sp.DB.UpsertFeed(item.FeedURL, item.Title, item.SiteURL, item.Description, item.Folder, LevelRegular)
		if err != nil {
			continue
		}
		if created {
			importedIDs = append(importedIDs, f.ID)
		} else {
			existingCount++
		}
	}
	sp.InvalidateBootstrap()

	shouldFetch := r.URL.Query().Get("fetch") != "false"
	if shouldFetch && len(importedIDs) > 0 {
		s.fetcher.RefreshFeeds(context.Background(), sp.DB, sp.Refresh, importedIDs, sp.InvalidateBootstrap)
	}

	writeJSON(w, 200, map[string]any{
		"imported": len(importedIDs),
		"existing": existingCount,
		"total":    len(parsed),
		"refresh":  sp.Refresh.Snapshot(),
	})
}

func (s *Server) handleOpmlExport(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	feeds, _ := sp.DB.ListFeeds()
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-subscriptions.opml"`, sp.User.Username))
	_, _ = w.Write([]byte(ExportOPML(feeds)))
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var body struct {
		FeedIDs []int64 `json:"feed_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.fetcher.RefreshFeeds(context.Background(), sp.DB, sp.Refresh, body.FeedIDs, sp.InvalidateBootstrap)
	if len(body.FeedIDs) == 0 {
		s.refreshSharedPool()
	}
	writeJSON(w, 200, map[string]any{"refresh": sp.Refresh.Snapshot()})
}

func (s *Server) handleRefreshStatus(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	writeJSON(w, 200, map[string]any{"refresh": sp.Refresh.Snapshot()})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var body struct {
		ShareRankStats     *bool    `json:"share_rank_stats"`
		EngagementSlider   *float64 `json:"engagement_slider"`
		PostsPerBlog       *int     `json:"posts_per_blog"`
		FeedOrder          *string  `json:"feed_order"`
		RecencyWeight      *float64 `json:"recency_weight"`
		Serendipity        *float64 `json:"serendipity"`
		MaxPerBlog         *int     `json:"max_per_blog"`
		DiscoveryPerDay    *int     `json:"discovery_per_day"`
		DiscoveryScope     *string  `json:"discovery_scope"`
		ShareSubscriptions *bool    `json:"share_subscriptions"`
		InterestTopics     *string  `json:"interest_topics"`
		Theme              *string  `json:"theme"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	if body.ShareRankStats != nil {
		if r.Header.Get("Authorization") != "" {
			writeErr(w, 403, "Change diagnostic sharing in a signed-in browser")
			return
		}
		if err := sp.DB.setRankConsent(*body.ShareRankStats); err != nil {
			writeErr(w, 500, "Could not change diagnostic sharing")
			return
		}
	}
	if body.EngagementSlider != nil {
		_ = sp.DB.UpdateSetting("engagement_slider", fmt.Sprintf("%.2f", clamp01(*body.EngagementSlider)))
	}
	if body.PostsPerBlog != nil {
		_ = sp.DB.UpdateSetting("posts_per_blog", strconv.Itoa(max(1, min(10, *body.PostsPerBlog))))
	}
	if body.FeedOrder != nil {
		if _, err := ParseFeedOrder(*body.FeedOrder); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		_ = sp.DB.UpdateSetting("feed_order", *body.FeedOrder)
	}
	if body.RecencyWeight != nil {
		_ = sp.DB.UpdateSetting("recency_weight", fmt.Sprintf("%.2f", clamp01(*body.RecencyWeight)))
	}
	if body.Serendipity != nil {
		v := *body.Serendipity
		if v < 0 {
			v = 0
		} else if v > 0.6 {
			v = 0.6
		}
		_ = sp.DB.UpdateSetting("serendipity", fmt.Sprintf("%.2f", v))
	}
	if body.MaxPerBlog != nil {
		_ = sp.DB.UpdateSetting("max_per_blog", strconv.Itoa(max(1, min(5, *body.MaxPerBlog))))
	}
	if body.DiscoveryPerDay != nil {
		_ = sp.DB.UpdateSetting("discovery_per_day", strconv.Itoa(max(0, min(5, *body.DiscoveryPerDay))))
	}
	if body.DiscoveryScope != nil {
		if _, err := ParseDiscoveryScope(*body.DiscoveryScope); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		_ = sp.DB.UpdateSetting("discovery_scope", *body.DiscoveryScope)
	}
	if body.ShareSubscriptions != nil {
		if r.Header.Get("Authorization") != "" {
			writeErr(w, 403, "Change subscription sharing in a signed-in browser")
			return
		}
		// Affects which feeds enter the shared pool, so refresh it.
		_ = sp.DB.UpdateSetting("share_subscriptions", strconv.FormatBool(*body.ShareSubscriptions))
		s.refreshSharedPool()
	}
	if body.InterestTopics != nil {
		_ = sp.DB.UpdateSetting("interest_topics", strings.TrimSpace(*body.InterestTopics))
	}
	if body.Theme != nil {
		if _, err := ParseTheme(*body.Theme); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		_ = sp.DB.UpdateSetting("theme", *body.Theme)
	}

	sp.InvalidateBootstrap()
	settings, _ := sp.DB.GetSettings()
	writeJSON(w, 200, map[string]any{"settings": settings})
}

func (s *Server) handleMinifluxConfig(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	writeJSON(w, 200, GetMinifluxConfig(sp.DB))
}

func (s *Server) handleMinifluxSync(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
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
	settings, _ := sp.DB.GetSettings()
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

	res, err := SyncFromMiniflux(r.Context(), sp.DB, s.fetcher.Client, u, k, body.ImportMissingFeeds, maxE)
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
		cfg = SaveMinifluxConfig(sp.DB, u, k, body.PushReadState)
	} else {
		cfg = GetMinifluxConfig(sp.DB)
	}
	sp.InvalidateBootstrap()
	if res.FeedsImported > 0 {
		s.fetcher.RefreshFeeds(context.Background(), sp.DB, sp.Refresh, nil, sp.InvalidateBootstrap)
	}
	writeJSON(w, 200, map[string]any{"result": res, "config": cfg})
}

func (s *Server) handleMinifluxClear(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	ClearMinifluxConfig(sp.DB)
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]any{"cleared": true})
}

func suggestionsForFeed(db *DB, feedID int64) []RuleSuggestion {
	posts, _ := db.ListPostsForFeed(feedID, 200)
	rules, _ := db.ListRules(&feedID)
	dismissed, _ := db.ListDismissedSuggestions(feedID)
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
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") ||
			strings.HasSuffix(r.URL.Path, "/audio") ||
			strings.HasSuffix(r.URL.Path, "/icon") ||
			strings.HasSuffix(r.URL.Path, "/export-db") ||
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

const DefaultShutdownTimeout = 5 * time.Second
