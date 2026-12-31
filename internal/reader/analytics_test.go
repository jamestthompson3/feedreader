package reader

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestSharedCrawlAnalytics(t *testing.T) {
	dir := t.TempDir()
	sys, err := OpenSystemDB(filepath.Join(dir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	pool, err := OpenDB(filepath.Join(dir, "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.poolMetrics = sys.analytics
	private, err := OpenDB(filepath.Join(dir, "personal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/feed" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<rss version="2.0"><channel><title>Example</title><item><title>Sample</title><guid>one</guid></item></channel></rss>`))
	}))
	defer site.Close()
	add := func(d *DB, path string) Feed {
		t.Helper()
		feed, _, err := d.UpsertFeed(site.URL+path, "Sample", "", "", "", LevelPool)
		if err != nil {
			t.Fatal(err)
		}
		return feed
	}
	add(pool, "/feed")
	add(pool, "/bad")
	f := NewFetcher()
	if _, err := f.FetchSingleFeed(context.Background(), private, add(private, "/feed")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		done := make(chan struct{})
		f.RefreshFeeds(context.Background(), pool, NewRefreshMachine(), nil, func() { close(done) })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("refresh did not complete")
		}
		rows, err := sys.analytics.recent(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		counts := map[string]operationTotals{}
		for _, row := range rows {
			counts[row.Operation] = counts[row.Operation].plus(row.operationTotals)
		}
		n := int64(i)
		if len(counts) != 3 || counts["pool_refresh"].Runs != n || counts["pool_refresh"].Failures != n || counts["pool_feed"].Runs != 2*n || counts["pool_feed"].Failures != n || counts["pool_index"].Items != n || counts["pool_refresh"].MaxUS <= 0 {
			t.Fatalf("unexpected counters: %+v", counts)
		}
	}
}

func TestAnalyticsUpgradeAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE rank_reports(week TEXT,version TEXT,report TEXT); INSERT INTO rank_reports VALUES('2026-01-05','baseline-1','null')`)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	sys, err := OpenSystemDB(path)
	if err != nil {
		t.Fatal(err)
	}
	sys.analytics.observe("bootstrap_build", time.Now(), false, 0)
	if err := sys.Close(); err != nil {
		t.Fatal(err)
	}
	sys, err = OpenSystemDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	a := sys.analytics
	var n int
	if err := a.sql.QueryRow(`SELECT count(*) FROM rank_reports WHERE report='null'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("lost or duplicated suppression: %d %v", n, err)
	}
	if err := a.sql.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT IN ('daily_operations','rank_reports')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unexpected analytics tables: %d %v", n, err)
	}
	if rows, err := a.recent(time.Now()); err != nil || len(rows) != 1 || rows[0].Runs != 1 {
		t.Fatalf("lost operations on close: %+v %v", rows, err)
	}
	if err := a.flush(time.Now().UTC().AddDate(0, 0, 90)); err != nil {
		t.Fatal(err)
	}
	if err := a.sql.QueryRow(`SELECT count(*) FROM daily_operations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired operations remain: %d %v", n, err)
	}
}
