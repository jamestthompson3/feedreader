package reader

import (
	"bytes"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"calm-reader/web"
)

func TestSubscriptionPoolSync(t *testing.T) {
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

	alice, err := sysDB.CreateUser("alice", "alice-pass", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := sysDB.CreateUser("bob", "bob-pass", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	aSpace, _ := spaces.Get(alice)
	bSpace, _ := spaces.Get(bob)

	// Both subscribe to shared.example; only Alice subscribes to niche.example.
	_, _, _ = aSpace.DB.UpsertFeed("https://shared.example/rss", "Shared Blog", "https://shared.example", "", "", LevelRegular)
	_, _, _ = aSpace.DB.UpsertFeed("https://niche.example/rss", "Niche Blog", "https://niche.example", "", "", LevelRegular)
	_, _, _ = bSpace.DB.UpsertFeed("https://shared.example/rss", "Shared Blog", "https://shared.example", "", "", LevelRegular)

	// A manually added pool feed must remain untouched by sync.
	manual, _, _ := discDB.UpsertFeed("https://manual.example/rss", "Manual Pool", "https://manual.example", "", "", LevelPool)
	_ = discDB.SetFeedAddedBy(manual.ID, "alice")

	srv := NewServer(sysDB, spaces, discDB, NewFetcher(), NewAudioManager(dir), web.StaticFS())

	// Neither user opted in: nothing synced.
	if err := srv.reconcileSubscriptionPool(); err != nil {
		t.Fatal(err)
	}
	if feeds, _ := discDB.ListFeeds(); len(feeds) != 1 {
		t.Fatalf("expected only manual pool feed before opt-in, got %d", len(feeds))
	}

	// Only Alice opts in (k=1): still nothing synced.
	_ = aSpace.DB.UpdateSetting("share_subscriptions", "true")
	if err := srv.reconcileSubscriptionPool(); err != nil {
		t.Fatal(err)
	}
	if feeds, _ := discDB.ListFeeds(); len(feeds) != 1 {
		t.Fatalf("k=1 leaked a feed into the pool: %+v", feeds)
	}

	// Bob also opts in (k=2 on shared.example, k=1 on niche.example).
	_ = bSpace.DB.UpdateSetting("share_subscriptions", "true")
	if err := srv.reconcileSubscriptionPool(); err != nil {
		t.Fatal(err)
	}
	feeds, _ := discDB.ListFeeds()
	if len(feeds) != 2 {
		t.Fatalf("expected manual + shared.example, got %+v", feeds)
	}
	var synced Feed
	for _, f := range feeds {
		if f.FeedURL == "https://shared.example/rss" {
			synced = f
		}
		if f.FeedURL == "https://niche.example/rss" {
			t.Fatal("niche.example (k=1) must not enter pool")
		}
	}
	if synced.ID == 0 || !synced.IsSyncedPool() {
		t.Fatalf("expected synced pool feed, got %+v", synced)
	}
	if synced.AddedBy != "" {
		t.Fatalf("synced pool feed leaked contributor %q", synced.AddedBy)
	}

	// Synced pool feeds cannot be deleted via API, even by an admin.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	pass := "alice-pass"
	loginResp, err := client.Post(ts.URL+"/api/auth/login", "application/json", bytes.NewBufferString(`{"username":"alice","password":"`+pass+`"}`))
	if err != nil || loginResp.StatusCode != 200 {
		t.Fatalf("login failed: %v", err)
	}
	loginResp.Body.Close()

	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/discovery/pools/"+jsonInt(synced.ID), nil)
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting synced pool, got %d", delResp.StatusCode)
	}

	// share_subscriptions is browser-only (rejects Authorization header).
	_, rawTok, err := sysDB.CreateAPIToken(alice.ID, "agent", ScopeReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	tokReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/settings", bytes.NewBufferString(`{"share_subscriptions":false}`))
	tokReq.Header.Set("Authorization", "Bearer "+rawTok)
	tokReq.Header.Set("Content-Type", "application/json")
	tokResp, err := http.DefaultClient.Do(tokReq)
	if err != nil {
		t.Fatal(err)
	}
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for token changing share_subscriptions, got %d", tokResp.StatusCode)
	}

	// Bob opts out -> count drops to 1 -> synced feed is removed, manual pool stays.
	_ = bSpace.DB.UpdateSetting("share_subscriptions", "false")
	if err := srv.reconcileSubscriptionPool(); err != nil {
		t.Fatal(err)
	}
	feeds, _ = discDB.ListFeeds()
	if len(feeds) != 1 || feeds[0].FeedURL != "https://manual.example/rss" {
		t.Fatalf("expected synced feed removed after opt-out, got %+v", feeds)
	}
}
