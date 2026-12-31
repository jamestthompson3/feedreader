package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/net/html"
)

// MCP JSON-RPC 2.0 types (Streamable HTTP transport at POST /mcp)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *mcpError `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	writeTool   bool
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	u, scope, err := s.authenticateRequest(r)
	if err != nil || u == nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="calm-reader"`)
		writeErr(w, http.StatusUnauthorized, "Authentication required (use Authorization: Bearer cr_...)")
		return
	}
	sp, err := s.spaces.Get(*u)
	if err != nil {
		writeErr(w, 500, "Could not open user database")
		return
	}

	var req mcpRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 200, mcpResponse{
			JSONRPC: "2.0",
			Error:   &mcpError{Code: -32700, Message: "Parse error: " + err.Error()},
		})
		return
	}

	// JSON-RPC notifications (no ID) return 202 Accepted with empty body
	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, 200, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{
					"name":    "calm-reader",
					"version": BuildVersion,
				},
			},
		})

	case "ping":
		writeJSON(w, 200, mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})

	case "tools/list":
		all := mcpToolDefinitions()
		visible := make([]mcpToolDef, 0, len(all))
		for _, td := range all {
			if td.writeTool && !scope.CanWrite() {
				continue
			}
			visible = append(visible, td)
		}
		writeJSON(w, 200, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": visible},
		})

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSON(w, 200, mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &mcpError{Code: -32602, Message: "Invalid params"},
			})
			return
		}
		result, isErr := s.dispatchMCPTool(r.Context(), sp, scope, params.Name, params.Arguments)
		rawText, _ := json.MarshalIndent(result, "", "  ")
		writeJSON(w, 200, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(rawText)}},
				"isError": isErr,
			},
		})

	default:
		writeJSON(w, 200, mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpError{Code: -32601, Message: "Method not found: " + req.Method},
		})
	}
}

func mcpToolDefinitions() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "get_feed",
			Description: "Get a compact list of articles/podcasts from the user's feed (Chronological, Reading Garden, Discovery, or Saved).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":  map[string]any{"type": "string", "enum": []string{"chronological", "chefs-choice", "discovery", "saved"}, "description": "Which feed view to return (default: chronological). Use chefs-choice for Reading Garden."},
					"limit": map[string]any{"type": "integer", "description": "Maximum number of items (default: 20, max: 50)"},
				},
			},
		},
		{
			Name:        "search_posts",
			Description: "Search across the user's subscribed feeds, posts, and tags.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query"},
					"limit": map[string]any{"type": "integer", "description": "Max results (default: 15)"},
				},
			},
		},
		{
			Name:        "read_post",
			Description: "Read a post's clean plain-text content (token-efficient, no raw HTML). Set fetch_full=true to download full text for summary-only feeds.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"post_id"},
				"properties": map[string]any{
					"post_id":      map[string]any{"type": "integer"},
					"is_discovery": map[string]any{"type": "boolean", "description": "True if this post came from mode='discovery'"},
					"fetch_full":   map[string]any{"type": "boolean", "description": "Fetch full article from original URL if stored content is short"},
				},
			},
		},
		{
			Name:        "list_feeds",
			Description: "List the user's subscribed blogs, podcasts, and YouTube channels with their levels and tags.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"level": map[string]any{"type": "string", "enum": []string{"pinned", "regular", "quiet", "bookmark"}},
				},
			},
		},
		{
			Name:        "get_algorithm_profile",
			Description: "Inspect the user's Reading Garden algorithm settings, Scour-style interest topics, and learned time-weighted topic preferences.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "save_post",
			Description: "Bookmark/save (or unsave) a post to the user's Saved list.",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"post_id"},
				"properties": map[string]any{
					"post_id":      map[string]any{"type": "integer"},
					"is_discovery": map[string]any{"type": "boolean"},
					"saved":        map[string]any{"type": "boolean", "description": "Default: true"},
				},
			},
		},
		{
			Name:        "dismiss_post",
			Description: "Dismiss a post as not interesting (removes from unread feed and trains the personal content classifier).",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"post_id"},
				"properties": map[string]any{
					"post_id":      map[string]any{"type": "integer"},
					"is_discovery": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "tag_post",
			Description: "Set tags on an article.",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"post_id", "tags"},
				"properties": map[string]any{
					"post_id": map[string]any{"type": "integer"},
					"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        "tag_feed",
			Description: "Set tags on a subscribed feed.",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"feed_id", "tags"},
				"properties": map[string]any{
					"feed_id": map[string]any{"type": "integer"},
					"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        "add_filter_rule",
			Description: "Add a transparent per-blog filter rule (e.g. hide posts where title contains 'Open Thread' or word_count < 500).",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"feed_id", "field", "operator", "value"},
				"properties": map[string]any{
					"feed_id":  map[string]any{"type": "integer"},
					"field":    map[string]any{"type": "string", "enum": []string{"title", "word_count", "tag", "author"}},
					"operator": map[string]any{"type": "string", "enum": []string{"contains", "not_contains", "lt", "gt"}},
					"value":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "subscribe",
			Description: "Subscribe to a blog, podcast RSS, YouTube channel, r/subreddit, or Discovery Pool (e.g. substack:science).",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"url"},
				"properties": map[string]any{
					"url":   map[string]any{"type": "string"},
					"level": map[string]any{"type": "string", "enum": []string{"pinned", "regular", "quiet", "bookmark", "pool"}},
				},
			},
		},
		{
			Name:        "update_interest_topics",
			Description: "Update the user's comma-separated Scour-style interest topics for Reading Garden and Discovery.",
			writeTool:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"topics"},
				"properties": map[string]any{
					"topics": map[string]any{"type": "string", "description": "Comma-separated interest phrases"},
				},
			},
		},
	}
}

func (s *Server) dispatchMCPTool(ctx context.Context, sp *UserSpace, scope TokenScope, name string, rawArgs json.RawMessage) (any, bool) {
	if len(rawArgs) == 0 {
		rawArgs = []byte("{}")
	}

	requireWrite := func() (any, bool) {
		if !scope.CanWrite() {
			return map[string]string{"error": "This token has read-only scope; create a read_write token to modify your feed."}, true
		}
		return nil, false
	}

	switch name {
	case "get_feed":
		var a struct {
			Mode  string `json:"mode"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.Mode == "" {
			a.Mode = "chronological"
		}
		if a.Limit <= 0 || a.Limit > 50 {
			a.Limit = 20
		}
		snap, _, err := s.assembleBootstrap(sp)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		var posts []Post
		switch a.Mode {
		case "chefs-choice":
			posts = snap["chefs_choice"].(map[string]any)["posts"].([]Post)
		case "discovery":
			posts = snap["chefs_choice"].(map[string]any)["discovery_posts"].([]Post)
		case "saved":
			posts = snap["saved"].([]Post)
		default:
			ch := snap["chronological"].(map[string][]Post)
			posts = append(append(append([]Post{}, ch["pinned"]...), ch["regular"]...), ch["quiet"]...)
		}
		if len(posts) > a.Limit {
			posts = posts[:a.Limit]
		}
		return map[string]any{"mode": a.Mode, "count": len(posts), "posts": compactPostsForAgent(posts)}, false

	case "search_posts":
		var a struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.Limit <= 0 || a.Limit > 50 {
			a.Limit = 15
		}
		feeds, posts, err := sp.DB.Search(a.Query, a.Limit)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{"feeds": feeds, "posts": compactPostsForAgent(posts)}, false

	case "read_post":
		var a struct {
			PostID      int64 `json:"post_id"`
			IsDiscovery bool  `json:"is_discovery"`
			FetchFull   bool  `json:"fetch_full"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		targetDB := sp.DB
		if a.IsDiscovery {
			targetDB = s.discoveryDB
		}
		post, err := targetDB.GetPost(a.PostID)
		if err != nil || post == nil {
			return map[string]string{"error": "Post not found"}, true
		}
		if a.FetchFull && post.WordCount < 150 && post.URL != "" {
			if cleanHTML, summary, wc, fErr := s.fetcher.FetchFullArticle(ctx, post.URL); fErr == nil && wc > post.WordCount {
				if upd, _ := targetDB.UpdatePostContent(post.ID, cleanHTML, summary, wc); upd != nil {
					post = upd
				}
			}
		}
		return map[string]any{
			"id":           post.ID,
			"is_discovery": a.IsDiscovery,
			"title":        post.Title,
			"feed_title":   post.FeedTitle,
			"author":       post.Author,
			"url":          post.URL,
			"published_at": post.PublishedAt,
			"word_count":   post.WordCount,
			"tags":         post.Tags,
			"audio_url":    post.AudioURL,
			"text":         htmlToPlainText(post.ContentHTML),
		}, false

	case "list_feeds":
		var a struct {
			Level string `json:"level"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		feeds, err := sp.DB.ListFeeds()
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if a.Level != "" {
			filtered := []Feed{}
			for _, f := range feeds {
				if string(f.Level) == a.Level {
					filtered = append(filtered, f)
				}
			}
			feeds = filtered
		}
		return map[string]any{"count": len(feeds), "feeds": feeds}, false

	case "get_algorithm_profile":
		snap, _, err := s.assembleBootstrap(sp)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		return map[string]any{
			"settings":       snap["settings"],
			"learned_topics": snap["learned_topics"],
			"pool_feeds":     snap["pool_feeds"],
		}, false

	case "save_post":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			PostID      int64 `json:"post_id"`
			IsDiscovery bool  `json:"is_discovery"`
			Saved       *bool `json:"saved"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		saved := a.Saved == nil || *a.Saved
		if a.IsDiscovery {
			dp, err := s.discoveryDB.GetPost(a.PostID)
			if err != nil || dp == nil {
				return map[string]string{"error": "Discovery post not found"}, true
			}
			personal, err := sp.DB.discoveryCopy(dp, true)
			if err != nil || personal == nil {
				return map[string]string{"error": "Could not copy Discovery post"}, true
			}
			if _, err := sp.DB.SetPostSaved(personal.ID, saved); err != nil {
				return map[string]string{"error": "Could not update saved post"}, true
			}
			sp.InvalidateBootstrap()
			return map[string]any{"saved": saved, "title": dp.Title}, false
		}
		post, err := sp.DB.SetPostSaved(a.PostID, saved)
		if err != nil || post == nil {
			return map[string]string{"error": "Post not found"}, true
		}
		sp.InvalidateBootstrap()
		return map[string]any{"post_id": post.ID, "saved": saved, "title": post.Title}, false

	case "dismiss_post":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			PostID      int64 `json:"post_id"`
			IsDiscovery bool  `json:"is_discovery"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.IsDiscovery {
			dp, err := s.discoveryDB.GetPost(a.PostID)
			if err != nil || dp == nil {
				return map[string]string{"error": "Discovery post not found"}, true
			}
			_ = sp.DB.SetDiscoveryFeedback(dp.URL, "dismissed", dp.Title, dp.Summary)
			sp.InvalidateBootstrap()
			return map[string]any{"dismissed": true, "title": dp.Title}, false
		}
		post, err := sp.DB.TransitionPostDismiss(a.PostID, true)
		if err != nil || post == nil {
			return map[string]string{"error": "Post not found"}, true
		}
		sp.InvalidateBootstrap()
		return map[string]any{"post_id": post.ID, "dismissed": true, "title": post.Title}, false

	case "tag_post":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			PostID int64    `json:"post_id"`
			Tags   []string `json:"tags"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		post, err := sp.DB.UpdatePostTags(a.PostID, a.Tags)
		if err != nil || post == nil {
			return map[string]string{"error": "Post not found"}, true
		}
		sp.InvalidateBootstrap()
		return map[string]any{"post_id": post.ID, "tags": post.Tags}, false

	case "tag_feed":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			FeedID int64    `json:"feed_id"`
			Tags   []string `json:"tags"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		feed, err := sp.DB.UpdateFeedTags(a.FeedID, a.Tags)
		if err != nil || feed == nil {
			return map[string]string{"error": "Feed not found"}, true
		}
		sp.InvalidateBootstrap()
		return map[string]any{"feed_id": feed.ID, "tags": feed.Tags}, false

	case "add_filter_rule":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			FeedID   int64  `json:"feed_id"`
			Field    string `json:"field"`
			Operator string `json:"operator"`
			Value    string `json:"value"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		rule, err := sp.DB.AddRule(a.FeedID, a.Field, a.Operator, a.Value)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		sp.InvalidateBootstrap()
		return map[string]any{"rule": rule}, false

	case "subscribe":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			URL   string `json:"url"`
			Level string `json:"level"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.Level == "" {
			a.Level = string(LevelRegular)
		}
		lvl, err := ParseFeedLevel(a.Level)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		feedURL, title, err := s.fetcher.DiscoverFeedURL(ctx, a.URL)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		targetDB := sp.DB
		if lvl.IsDiscoveryPool() {
			targetDB = s.discoveryDB
		}
		feed, created, err := targetDB.UpsertFeed(feedURL, title, "", "", "", lvl)
		if err != nil {
			return map[string]string{"error": err.Error()}, true
		}
		if lvl.IsDiscoveryPool() && created {
			_ = targetDB.SetFeedAddedBy(feed.ID, sp.User.Username)
		}
		newCount, _ := s.fetcher.FetchSingleFeed(ctx, targetDB, feed)
		if lvl.IsDiscoveryPool() {
			s.spaces.InvalidateAllBootstraps()
		} else {
			sp.InvalidateBootstrap()
		}
		return map[string]any{"feed": feed, "created": created, "new_posts": newCount}, false

	case "update_interest_topics":
		if res, denied := requireWrite(); denied {
			return res, true
		}
		var a struct {
			Topics string `json:"topics"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		_ = sp.DB.UpdateSetting("interest_topics", strings.TrimSpace(a.Topics))
		sp.InvalidateBootstrap()
		return map[string]any{"interest_topics": strings.TrimSpace(a.Topics)}, false

	default:
		return map[string]string{"error": fmt.Sprintf("Unknown tool: %s", name)}, true
	}
}

func compactPostsForAgent(posts []Post) []map[string]any {
	out := make([]map[string]any, 0, len(posts))
	for _, p := range posts {
		item := map[string]any{
			"id":           p.ID,
			"title":        p.Title,
			"feed_title":   p.FeedTitle,
			"url":          p.URL,
			"published_at": p.PublishedAt,
			"word_count":   p.WordCount,
			"summary":      p.Summary,
			"tags":         p.Tags,
		}
		if p.IsDiscovery {
			item["is_discovery"] = true
			item["discovery_source"] = p.DiscoverySource
		}
		if p.PickReason != "" {
			item["pick_reason"] = p.PickReason
		}
		if p.AudioURL != "" {
			item["has_audio"] = true
			item["audio_duration"] = p.AudioDuration
		}
		out = append(out, item)
	}
	return out
}

func htmlToPlainText(rawHTML string) string {
	if strings.TrimSpace(rawHTML) == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return rawHTML
	}
	blockTags := map[string]bool{
		"p": true, "div": true, "h1": true, "h2": true, "h3": true, "h4": true,
		"li": true, "blockquote": true, "pre": true, "tr": true, "br": true,
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && blockTags[n.Data] {
			b.WriteByte('\n')
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && blockTags[n.Data] {
			b.WriteByte('\n')
		}
	}
	walk(doc)
	lines := strings.Split(b.String(), "\n")
	var clean []string
	for _, line := range lines {
		t := strings.Join(strings.Fields(line), " ")
		if t != "" {
			clean = append(clean, t)
		}
	}
	return strings.Join(clean, "\n\n")
}
