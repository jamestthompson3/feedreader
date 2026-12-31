package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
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

	// Substack Discovery Pool shorthand parsing (categories & writer recommendations)
	u1, t1, ok1 := ParseSubstackDiscoveryInput("substack:technology")
	if !ok1 || u1 != "substack:category:technology" || t1 != "Substack: Technology" {
		t.Fatalf("unexpected category parse: %q %q %v", u1, t1, ok1)
	}
	u2, t2, ok2 := ParseSubstackDiscoveryInput("substack:recs:https://www.construction-physics.com/")
	if !ok2 || u2 != "substack:recs:construction-physics.com" || !strings.Contains(t2, "construction-physics.com") {
		t.Fatalf("unexpected recs parse: %q %q %v", u2, t2, ok2)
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
	disc := BuildDiscoveryPicks(feeds, feeds, allPosts, map[int64][]FilterRule{}, clf, 2, "sqlite indexes", map[string]DiscoveryFeedback{})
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

func TestMultiUserAuthIsolationSharedDiscoveryAndDBExport(t *testing.T) {
	dir := t.TempDir()
	sysDB, err := OpenSystemDB(filepath.Join(dir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sysDB.Close()

	spaces, err := NewSpaceManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer spaces.CloseAll()

	discDB, err := OpenDB(filepath.Join(dir, "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer discDB.Close()

	// Seed admin (alice) and member (bob)
	alice, err := sysDB.CreateUser("alice", "alice-pass", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := sysDB.CreateUser("bob", "bob-pass", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a feed only in Alice's personal DB
	aliceSpace, err := spaces.Get(alice)
	if err != nil {
		t.Fatal(err)
	}
	f, _, _ := aliceSpace.DB.UpsertFeed("https://a.example/rss", "Alice Blog", "https://a.example", "", "", LevelRegular)
	_, _ = aliceSpace.DB.UpsertPosts(f.ID, []Post{
		{GUID: "a1", Title: "Hello World", ContentHTML: "<p>Full body</p>", WordCount: 400, PublishedAt: strPtr(time.Now().UTC().Format(time.RFC3339))},
	})

	// Seed a shared Discovery Pool in discovery.db (contributed by Alice)
	pool, _, _ := discDB.UpsertFeed("https://lobste.rs/rss", "Lobsters", "https://lobste.rs", "", "", LevelPool)
	_ = discDB.SetFeedAddedBy(pool.ID, "alice")
	_, _ = discDB.UpsertPosts(pool.ID, []Post{
		{GUID: "d1", Title: "Shared Discovery Essay", URL: "https://indie.example/essay", Summary: "Great read", WordCount: 1500, PublishedAt: strPtr(time.Now().UTC().Format(time.RFC3339))},
	})
	discPosts, _ := discDB.ListPostsForFeed(pool.ID, 5)
	discPostID := discPosts[0].ID

	srv := NewServer(sysDB, spaces, discDB, NewFetcher(), NewAudioManager(dir), web.StaticFS())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unauthenticated /api/bootstrap -> 401; PWA manifest & SW remain public
	if resp, err := http.Get(ts.URL + "/api/bootstrap"); err != nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401 unauthenticated, got %v (%v)", resp, err)
	}
	if resp, err := http.Get(ts.URL + "/sw.js"); err != nil || resp.StatusCode != 200 || resp.Header.Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("sw.js should be public: %v", err)
	}

	// Helper to log in a user with their own cookie jar
	loginClient := func(user, pass string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		r, err := c.Post(ts.URL+"/api/auth/login", "application/json", bytes.NewBufferString(`{"username":"`+user+`","password":"`+pass+`"}`))
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("login %s failed: %v", user, err)
		}
		r.Body.Close()
		return c
	}

	aliceClient := loginClient("alice", "alice-pass")
	bobClient := loginClient("bob", "bob-pass")

	healthURL := ts.URL + "/api/admin/algorithm-health"
	memberReport, err := bobClient.Post(healthURL, "application/json", nil)
	if err != nil || memberReport.StatusCode != http.StatusForbidden {
		t.Fatalf("expected member report access denied: %v, %v", memberReport, err)
	}
	memberReport.Body.Close()
	adminReport, err := aliceClient.Post(healthURL, "application/json", nil)
	if err != nil || adminReport.StatusCode != http.StatusOK || adminReport.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected admin report: %v, %v", adminReport, err)
	}
	adminReport.Body.Close()

	systemURL := ts.URL + "/api/admin/system-health"
	denied, err := bobClient.Post(systemURL, "application/json", nil)
	if err != nil || denied.StatusCode != http.StatusForbidden {
		t.Fatalf("member system health: %v %v", denied, err)
	}
	denied.Body.Close()

	// 2. Per-user DB isolation: Alice has 1 feed, Bob has 0 feeds
	var aSnap, bSnap map[string]any
	rA, _ := aliceClient.Get(ts.URL + "/api/bootstrap")
	_ = json.NewDecoder(rA.Body).Decode(&aSnap)
	rA.Body.Close()
	rB, _ := bobClient.Get(ts.URL + "/api/bootstrap")
	_ = json.NewDecoder(rB.Body).Decode(&bSnap)
	rB.Body.Close()
	health, err := aliceClient.Post(systemURL, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer health.Body.Close()
	var status struct {
		Feeds, Posts int
		Operations   []operationRow
	}
	if err := json.NewDecoder(health.Body).Decode(&status); err != nil || health.Header.Get("Cache-Control") != "no-store" || status.Feeds != 1 || status.Posts != len(discPosts) || len(status.Operations) < 2 || status.Operations[0].Operation == "" {
		t.Fatalf("system health: %+v %v", status, err)
	}

	if int(aSnap["total_feeds"].(float64)) != 1 || int(bSnap["total_feeds"].(float64)) != 0 {
		t.Fatalf("per-user isolation broken: alice=%v bob=%v", aSnap["total_feeds"], bSnap["total_feeds"])
	}

	// 3. Shared Discovery isolation: Alice dismisses shared discovery post -> hidden for Alice, still visible for Bob!
	dResp, _ := aliceClient.Post(ts.URL+"/api/discovery/posts/"+jsonInt(discPostID)+"/dismiss", "application/json", bytes.NewBufferString(`{"dismissed":true}`))
	if dResp.StatusCode != 200 {
		t.Fatalf("discovery dismiss failed: %d", dResp.StatusCode)
	}
	dResp.Body.Close()

	rA2, _ := aliceClient.Get(ts.URL + "/api/bootstrap")
	_ = json.NewDecoder(rA2.Body).Decode(&aSnap)
	rA2.Body.Close()
	rB2, _ := bobClient.Get(ts.URL + "/api/bootstrap")
	_ = json.NewDecoder(rB2.Body).Decode(&bSnap)
	rB2.Body.Close()

	aDisc := aSnap["chefs_choice"].(map[string]any)["discovery_posts"].([]any)
	bDisc := bSnap["chefs_choice"].(map[string]any)["discovery_posts"].([]any)
	if len(aDisc) != 0 || len(bDisc) != 1 {
		t.Fatalf("expected alice disc=0 bob disc=1, got alice=%d bob=%d", len(aDisc), len(bDisc))
	}

	// 3b. Opt-out of site-wide pools: Bob sets discovery_scope="mine" -> Alice's pool no longer surfaces for Bob
	optReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/settings", bytes.NewBufferString(`{"discovery_scope":"mine"}`))
	optReq.Header.Set("Content-Type", "application/json")
	optResp, _ := bobClient.Do(optReq)
	optResp.Body.Close()

	rB3, _ := bobClient.Get(ts.URL + "/api/bootstrap")
	_ = json.NewDecoder(rB3.Body).Decode(&bSnap)
	rB3.Body.Close()
	if len(bSnap["chefs_choice"].(map[string]any)["discovery_posts"].([]any)) != 0 {
		t.Fatalf("expected bob disc=0 after opting out of shared pools")
	}

	// Both databases start at ID 1. Feedback must only touch Alice's copy.
	discPath := ts.URL + "/api/discovery/posts/" + jsonInt(discPostID)
	for _, action := range []struct{ method, path, body string }{
		{"PATCH", "/rating", `{"rating":1}`},
		{"POST", "/save", `{"saved":true}`},
	} {
		req, err := http.NewRequest(action.method, discPath+action.path, strings.NewReader(action.body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := aliceClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("discovery feedback: %v, %v", resp, err)
		}
		resp.Body.Close()
	}
	original, err := aliceSpace.DB.GetPost(discPostID)
	if err != nil || original == nil || original.Rating != 0 || original.SavedAt != nil || original.Title != "Hello World" {
		t.Fatalf("personal post changed: %+v (%v)", original, err)
	}
	shared, err := discDB.GetPost(discPostID)
	if err != nil || shared == nil || shared.Rating != 0 || shared.SavedAt != nil {
		t.Fatalf("shared post changed: %+v (%v)", shared, err)
	}
	copies, err := aliceSpace.DB.ListSavedPosts(10)
	if err != nil || len(copies) != 1 || copies[0].Rating != 1 || copies[0].URL != shared.URL {
		t.Fatalf("wrong saved copy: %+v (%v)", copies, err)
	}

	// 4. Role enforcement: Bob (member) gets 403 on /api/admin/users; Alice (admin) gets 200
	if r, _ := bobClient.Get(ts.URL + "/api/admin/users"); r.StatusCode != 403 {
		t.Fatalf("expected 403 for member on admin endpoint, got %d", r.StatusCode)
	}
	if r, _ := aliceClient.Get(ts.URL + "/api/admin/users"); r.StatusCode != 200 {
		t.Fatalf("expected 200 for admin on admin endpoint, got %d", r.StatusCode)
	}

	// 5. Portable SQLite DB export returns a real standalone SQLite file
	expResp, err := aliceClient.Get(ts.URL + "/api/account/export-db")
	if err != nil || expResp.StatusCode != 200 {
		t.Fatalf("export-db failed: %v", err)
	}
	rawDB, _ := io.ReadAll(expResp.Body)
	expResp.Body.Close()
	if !bytes.HasPrefix(rawDB, []byte("SQLite format 3\x00")) {
		t.Fatalf("exported file is not a valid SQLite database (len=%d)", len(rawDB))
	}

	// 6. Self-service account registration creates a member + session cookie, and respects SetAllowSignup(false)
	regJar, _ := cookiejar.New(nil)
	regClient := &http.Client{Jar: regJar}
	regResp, err := regClient.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewBufferString(`{"username":"charlie","password":"[SECRET:password:dd4c81e550]"}`))
	if err != nil || regResp.StatusCode != 200 {
		t.Fatalf("register failed: %v", err)
	}
	regResp.Body.Close()
	if bResp, _ := regClient.Get(ts.URL + "/api/bootstrap"); bResp.StatusCode != 200 {
		t.Fatalf("registered user should be logged in, got %d", bResp.StatusCode)
	}
	srv.SetAllowSignup(false)
	if closedResp, _ := http.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewBufferString(`{"username":"dave","password":"[SECRET:password:516608f0fd]"}`)); closedResp.StatusCode != 403 {
		t.Fatalf("expected 403 when signup disabled, got %d", closedResp.StatusCode)
	}
	// 7. Admin can reset another user's password (revoking old sessions & enabling new login)
	resetResp, err := aliceClient.Post(
		ts.URL+"/api/admin/users/"+jsonInt(bob.ID)+"/password",
		"application/json",
		bytes.NewBufferString(`{"password":"[SECRET:password:newbobpass]"}`),
	)
	if err != nil || resetResp.StatusCode != 200 {
		t.Fatalf("admin password reset failed: %v", err)
	}
	resetResp.Body.Close()
	if oldSess, _ := bobClient.Get(ts.URL + "/api/bootstrap"); oldSess.StatusCode != 401 {
		t.Fatalf("expected bob's old session to be revoked after password reset, got %d", oldSess.StatusCode)
	}
	_ = loginClient("bob", "[SECRET:password:newbobpass]")
}

func TestAPITokensAndMCPEndpoint(t *testing.T) {
	dir := t.TempDir()
	sysDB, _ := OpenSystemDB(filepath.Join(dir, "system.db"))
	defer sysDB.Close()
	spaces, _ := NewSpaceManager(dir)
	defer spaces.CloseAll()
	discDB, _ := OpenDB(filepath.Join(dir, "discovery.db"))
	defer discDB.Close()

	alice, _ := sysDB.CreateUser("alice", "pass1234", RoleAdmin)
	aliceSp, _ := spaces.Get(alice)
	f, _, _ := aliceSp.DB.UpsertFeed("https://a.example/rss", "Alice Blog", "https://a.example", "", "", LevelRegular)
	_, _ = aliceSp.DB.UpsertPosts(f.ID, []Post{
		{GUID: "p1", Title: "SQLite Internals", URL: "https://a.example/1", ContentHTML: "<p>Hello <b>SQLite</b> world.</p>", Summary: "Hello SQLite", WordCount: 100, PublishedAt: strPtr(time.Now().UTC().Format(time.RFC3339))},
	})
	posts, _ := aliceSp.DB.ListPostsForFeed(f.ID, 5)
	pid := posts[0].ID

	_, readSecret, err := sysDB.CreateAPIToken(alice.ID, "Reader Bot", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	_, rwSecret, err := sysDB.CreateAPIToken(alice.ID, "Curator Bot", ScopeReadWrite)
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(sysDB, spaces, discDB, NewFetcher(), NewAudioManager(dir), web.StaticFS())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	mcpCall := func(token, payload string) map[string]any {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("mcp call failed: %v %v", resp, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	// 1. Initialize
	initRes := mcpCall(readSecret, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if initRes["result"].(map[string]any)["protocolVersion"] != "2025-03-26" {
		t.Fatalf("unexpected initialize: %+v", initRes)
	}

	// 2. Read-only token sees only read tools (5), read_write sees all 12
	readTools := mcpCall(readSecret, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)["result"].(map[string]any)["tools"].([]any)
	rwTools := mcpCall(rwSecret, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)["result"].(map[string]any)["tools"].([]any)
	if len(readTools) != 5 || len(rwTools) != 12 {
		t.Fatalf("expected 5 read / 12 rw tools, got %d / %d", len(readTools), len(rwTools))
	}

	// 3. read_post returns clean plain text (no <b> tags)
	rpRes := mcpCall(readSecret, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_post","arguments":{"post_id":`+jsonInt(pid)+`}}}`)
	txt := rpRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, "Hello SQLite world.") || strings.Contains(txt, "<b>") {
		t.Fatalf("expected clean plain text, got: %s", txt)
	}

	// 4. Read-only token denied on write tool (MCP) and on REST POST
	denyRes := mcpCall(readSecret, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"save_post","arguments":{"post_id":`+jsonInt(pid)+`}}}`)
	if denyRes["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected read token to be denied on save_post")
	}
	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/posts/"+jsonInt(pid)+"/save", bytes.NewBufferString(`{"saved":true}`))
	postReq.Header.Set("Authorization", "Bearer "+readSecret)
	if pr, _ := http.DefaultClient.Do(postReq); pr.StatusCode != 403 {
		t.Fatalf("expected 403 on REST POST with read token, got %d", pr.StatusCode)
	}

	// 5. Read-write token can save_post via MCP
	okRes := mcpCall(rwSecret, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"save_post","arguments":{"post_id":`+jsonInt(pid)+`}}}`)
	if okRes["result"].(map[string]any)["isError"] != false {
		t.Fatalf("expected rw token save_post to succeed: %+v", okRes)
	}
	saved, _ := aliceSp.DB.ListSavedPosts(5)
	if len(saved) != 1 || saved[0].ID != pid {
		t.Fatalf("expected post to be saved via MCP")
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
