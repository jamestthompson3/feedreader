package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"calm-reader/web"
)

func strPtr(s string) *string { return &s }

func TestExplicitStateMachines(t *testing.T) {
	// PostState transitions
	st, err := NextPostState(PostUnread, PostEventOpen, 0.0)
	if err != nil || st != PostInProgress {
		t.Fatalf("expected in_progress, got %v (%v)", st, err)
	}
	st, _ = NextPostState(st, PostEventProgress, 0.95)
	if st != PostRead {
		t.Fatalf("expected read at 0.95, got %v", st)
	}
	st, _ = NextPostState(st, PostEventDismiss, 0.95)
	if st != PostDismissed {
		t.Fatalf("expected dismissed, got %v", st)
	}
	st, _ = NextPostState(st, PostEventRestore, 0.0)
	if st != PostUnread {
		t.Fatalf("expected unread on restore, got %v", st)
	}

	// RefreshMachine rejects double-start
	rm := NewRefreshMachine()
	if !rm.Start(3) {
		t.Fatal("first Start should succeed")
	}
	if rm.Start(3) {
		t.Fatal("second Start while running should be rejected")
	}
	rm.RecordProgress(false)
	rm.RecordProgress(true)
	rm.Finish(UTCNowISO())
	snap := rm.Snapshot()
	if snap.Running || snap.Completed != 2 || snap.Errors != 1 {
		t.Fatalf("unexpected refresh snapshot: %+v", snap)
	}

	// YTDLPMachine enforces allowed transitions
	ym := NewYTDLPMachine()
	if err := ym.Transition(YTDLPChecking, "", "", ""); err != nil {
		t.Fatalf("missing -> checking should succeed: %v", err)
	}
	if err := ym.Transition(YTDLPDownloading, "", "", ""); err != nil {
		t.Fatalf("checking -> downloading should succeed: %v", err)
	}
	if err := ym.Transition(YTDLPChecking, "", "", ""); err == nil {
		t.Fatal("downloading -> checking should be rejected")
	}
	if err := ym.Transition(YTDLPReady, "2026.12.12", "/tmp/yt-dlp", ""); err != nil {
		t.Fatalf("downloading -> ready should succeed: %v", err)
	}
}

func TestOPMLAndSubstackCSVImport(t *testing.T) {
	opml := []byte(`<?xml version="1.0"?>
	<opml version="2.0"><body>
		<outline text="Essays"><outline title="dynomight" xmlUrl="https://dynomight.net/feed.xml" htmlUrl="https://dynomight.net/"/></outline>
		<outline title="dup" xmlUrl="https://dynomight.net/feed.xml"/>
	</body></opml>`)
	feeds := ParseImportFile(opml, "subs.opml")
	if len(feeds) != 1 || feeds[0].Folder != "Essays" {
		t.Fatalf("unexpected OPML parse: %+v", feeds)
	}

	csvData := []byte("name,url\nDynomight,dynomight\nAstral Codex Ten,https://www.astralcodexten.com\n")
	subFeeds := ParseImportFile(csvData, "subscriptions.csv")
	if len(subFeeds) != 2 {
		t.Fatalf("expected 2 substack feeds, got %d", len(subFeeds))
	}
	if subFeeds[0].FeedURL != "https://dynomight.substack.com/feed" {
		t.Fatalf("unexpected substack feed URL: %s", subFeeds[0].FeedURL)
	}
	if subFeeds[1].FeedURL != "https://www.astralcodexten.com/feed" {
		t.Fatalf("unexpected custom domain feed URL: %s", subFeeds[1].FeedURL)
	}
}

func TestSanitizeHTMLAndArticleExtraction(t *testing.T) {
	raw := `<p>Text<sup><a href="#fn1">1</a></sup></p><script>alert(1)</script><a href="/rel">Rel</a><table><tr><td>A</td></tr></table><div id="fn1">Note</div>`
	clean := SanitizeHTML(raw, "https://example.com/p/1")
	if strings.Contains(clean, "<script") {
		t.Fatal("script was not stripped")
	}
	if !strings.Contains(clean, `href="#fn1"`) || !strings.Contains(clean, `href="https://example.com/rel"`) {
		t.Fatalf("links not preserved/resolved: %s", clean)
	}
	if !strings.Contains(clean, `class="table-scroll"`) {
		t.Fatalf("table was not wrapped: %s", clean)
	}

	page := `<html><body><nav>Menu</nav><main><article><h1>Title</h1><p>This is a full-length readable article about SQLite indexes, query planners, and B-trees with enough text to pass the threshold comfortably across multiple sentences.</p><p>Second paragraph with additional rich details about performance tuning and WAL mode.</p></article></main><footer>Footer</footer></body></html>`
	art, _, wc := ExtractArticleHTML(page, "https://example.com/a")
	if !strings.Contains(art, "SQLite indexes") || strings.Contains(art, "Footer") || wc < 25 {
		t.Fatalf("article extraction failed (wc=%d): %s", wc, art)
	}
}

func TestContentClassifierAndDiscoveryPools(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rad, _, _ := db.UpsertFeed("https://theradavist.com/feed", "The Radavist", "https://theradavist.com", "", "", LevelRegular)
	now := time.Now().UTC()
	ts := func(d int) *string { return strPtr(now.AddDate(0, 0, -d).Format(time.RFC3339)) }

	_, _ = db.UpsertPosts(rad.ID, []Post{
		{GUID: "m1", Title: "Mountain Bike Suspension Fork Gear", Summary: "Testing 160mm travel mountain bike suspension fork.", PublishedAt: ts(5), WordCount: 900},
		{GUID: "m2", Title: "Enduro Mountain Bike Trail Suspension", Summary: "Downhill mountain bike suspension setup and gear.", PublishedAt: ts(4), WordCount: 900},
		{GUID: "t1", Title: "Handmade Steel Bikepacking Touring Bike", Summary: "Custom brazed steel touring frame for bikepacking.", PublishedAt: ts(3), WordCount: 1500},
		{GUID: "t2", Title: "Bikepacking Northern Japan on Steel", Summary: "Long-distance steel touring stories and frame bags.", PublishedAt: ts(2), WordCount: 1800},
		{GUID: "new_mtb", Title: "2026 Mountain Bike Suspension Gear", Summary: "Latest downhill forks and mountain bike suspension.", PublishedAt: ts(1), WordCount: 1000},
		{GUID: "new_tour", Title: "Handmade Steel Touring Bikepacking", Summary: "Custom steel touring geometry and bikepacking bags.", PublishedAt: ts(1), WordCount: 1000},
	})
	byGUID := map[string]Post{}
	posts, _ := db.ListPostsForFeed(rad.ID, 20)
	for _, p := range posts {
		byGUID[p.GUID] = p
	}
	_, _ = db.TransitionPostDismiss(byGUID["m1"].ID, true)
	_, _ = db.TransitionPostDismiss(byGUID["m2"].ID, true)
	prog := 0.95
	_, _ = db.TransitionPostReading(byGUID["t1"].ID, true, &prog, 120)
	_, _ = db.SetPostRating(byGUID["t1"].ID, 1)
	_, _ = db.TransitionPostReading(byGUID["t2"].ID, true, &prog, 120)
	_, _ = db.SetPostRating(byGUID["t2"].ID, 1)

	allPosts, _ := db.ListAllPostsMeta(100)
	clf := NewContentClassifier().Fit(allPosts, 0.55, "")
	if !clf.IsTrained() {
		t.Fatal("classifier should be trained")
	}
	if clf.Predict(byGUID["new_tour"]).Score <= 0.2 || clf.Predict(byGUID["new_mtb"]).Score >= -0.2 {
		t.Fatalf("unexpected topic scores: tour=%v mtb=%v", clf.Predict(byGUID["new_tour"]).Score, clf.Predict(byGUID["new_mtb"]).Score)
	}

	// Discovery pools: per-pool diversity with 2 pools
	p1, _, _ := db.UpsertFeed("https://lobste.rs/rss", "Lobsters", "https://lobste.rs", "", "", LevelPool)
	p2, _, _ := db.UpsertFeed("https://kagi.example/smallweb", "Kagi Small Web", "https://kagi.example", "", "", LevelPool)
	_, _ = db.UpsertPosts(p1.ID, []Post{{GUID: "l1", Title: "SQLite Indexes", URL: "https://a.example/1", Summary: "SQLite B-tree indexes", PublishedAt: ts(1), WordCount: 1500}})
	_, _ = db.UpsertPosts(p2.ID, []Post{
		{GUID: "k1", Title: "SQLite Indexes 2", URL: "https://b.example/1", Summary: "SQLite B-tree indexes", PublishedAt: ts(0), WordCount: 1500},
		{GUID: "k2", Title: "SQLite Indexes 3", URL: "https://b.example/2", Summary: "SQLite B-tree indexes", PublishedAt: ts(0), WordCount: 1500},
	})
	feeds, _ := db.ListFeeds()
	allPosts, _ = db.ListAllPostsMeta(100)
	clf = NewContentClassifier().Fit(allPosts, 0.55, "sqlite indexes")
	disc := BuildDiscoveryPicks(feeds, allPosts, map[int64][]FilterRule{}, clf, 2, "sqlite indexes")
	if len(disc) != 2 || disc[0].DiscoverySource == disc[1].DiscoverySource {
		t.Fatalf("expected 2 diverse discovery picks, got %+v", disc)
	}
}

func TestMinifluxSync(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "mf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	feed, _, _ := db.UpsertFeed("https://dynomight.net/feed.xml/", "dynomight", "https://dynomight.net", "", "", LevelRegular)
	_, _ = db.UpsertPosts(feed.ID, []Post{
		{GUID: "p1", Title: "Post One", URL: "https://dynomight.net/post-one/", PublishedAt: strPtr("2026-03-10T00:00:00Z"), WordCount: 1200},
		{GUID: "p2", Title: "Post Two", URL: "https://dynomight.net/post-two/", PublishedAt: strPtr("2026-03-12T00:00:00Z"), WordCount: 1200},
		{GUID: "p3", Title: "Old Purged", URL: "https://dynomight.net/old/", PublishedAt: strPtr("2024-01-01T00:00:00Z"), WordCount: 900},
		{GUID: "p4", Title: "Brand New", URL: "https://dynomight.net/new/", PublishedAt: strPtr("2026-03-20T00:00:00Z"), WordCount: 900},
	})

	mfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/feeds":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 42, "title": "dynomight", "feed_url": "https://www.dynomight.net/feed.xml",
				"site_url": "https://dynomight.net", "checked_at": "2026-03-15T00:00:00Z",
			}})
		case "/v1/feeds/42/entries":
			if r.URL.Query().Get("status") == "read" {
				_ = json.NewEncoder(w).Encode(map[string]any{"total": 1, "entries": []map[string]any{{
					"id": 1001, "feed_id": 42, "title": "Post One", "url": "http://dynomight.net/post-one",
					"status": "read", "starred": true, "changed_at": "2026-03-11T12:00:00Z",
				}}})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"total": 1, "entries": []map[string]any{{
					"id": 1002, "feed_id": 42, "title": "Post Two", "url": "https://dynomight.net/post-two/",
					"status": "unread", "starred": false, "published_at": "2026-03-12T12:00:00Z",
				}}})
			}
		case "/v1/entries":
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 1, "entries": []map[string]any{{
				"id": 9999, "feed_id": 42, "title": "Classic 2021", "url": "https://dynomight.net/classic/",
				"status": "read", "starred": true, "published_at": "2021-05-01T00:00:00Z",
				"content": "<p>Saved long ago.</p>",
			}}})
		}
	}))
	defer mfSrv.Close()

	res, err := SyncFromMiniflux(context.Background(), db, mfSrv.Client(), mfSrv.URL, "tok", false, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if res.FeedsMatched != 1 || res.StarredSynced != 2 {
		t.Fatalf("unexpected sync result: %+v", res)
	}
	saved, _ := db.ListSavedPosts(10)
	if len(saved) != 2 {
		t.Fatalf("expected 2 saved posts, got %d", len(saved))
	}
}

func TestHTTPBootstrapPWAAndMutations(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "http.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	f, _, _ := db.UpsertFeed("https://a.example/rss", "Blog A", "https://a.example", "", "", LevelRegular)
	_, _ = db.UpsertPosts(f.ID, []Post{
		{GUID: "a1", Title: "Hello World", ContentHTML: "<p>Full body</p>", WordCount: 400, PublishedAt: strPtr("2026-03-10T10:00:00Z")},
	})
	posts, _ := db.ListPostsForFeed(f.ID, 10)
	pid := posts[0].ID

	srv := NewServer(db, NewFetcher(), NewAudioManager(filepath.Join(dir, "data")), web.StaticFS())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// PWA manifest & SW
	resp, err := http.Get(ts.URL + "/manifest.webmanifest")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("manifest failed: %v", err)
	}
	resp.Body.Close()

	swResp, err := http.Get(ts.URL + "/sw.js")
	if err != nil || swResp.StatusCode != 200 || swResp.Header.Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("sw.js failed: %v", err)
	}
	swResp.Body.Close()

	// Bootstrap + Offline text bundle
	bootResp, err := http.Get(ts.URL + "/api/bootstrap")
	if err != nil || bootResp.StatusCode != 200 {
		t.Fatalf("bootstrap failed: %v", err)
	}
	var snap map[string]any
	_ = json.NewDecoder(bootResp.Body).Decode(&snap)
	bootResp.Body.Close()
	if int(snap["total_feeds"].(float64)) != 1 {
		t.Fatalf("unexpected total_feeds: %v", snap["total_feeds"])
	}

	bunResp, _ := http.Get(ts.URL + "/api/offline/text-bundle")
	var bun struct {
		Posts []Post `json:"posts"`
	}
	_ = json.NewDecoder(bunResp.Body).Decode(&bun)
	bunResp.Body.Close()
	if len(bun.Posts) != 1 || bun.Posts[0].ContentHTML != "<p>Full body</p>" {
		t.Fatalf("unexpected text bundle: %+v", bun.Posts)
	}

	// Dismiss + Undo + Save + Theme
	dResp, _ := http.Post(ts.URL+"/api/posts/"+jsonInt(pid)+"/dismiss", "application/json", bytes.NewBufferString(`{"dismissed":true}`))
	if dResp.StatusCode != 200 {
		t.Fatalf("dismiss status %d", dResp.StatusCode)
	}
	dResp.Body.Close()

	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/settings", bytes.NewBufferString(`{"theme":"eink-dark"}`))
	req.Header.Set("Content-Type", "application/json")
	sResp, _ := http.DefaultClient.Do(req)
	if sResp.StatusCode != 200 {
		t.Fatalf("theme update failed: %d", sResp.StatusCode)
	}
	sResp.Body.Close()
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
