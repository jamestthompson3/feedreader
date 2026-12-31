package reader

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRankConsentAndAccountReuse(t *testing.T) {
	dir := t.TempDir()
	sys, err := OpenSystemDB(filepath.Join(dir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	spaces, err := NewSpaceManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer spaces.CloseAll()
	user, err := sys.CreateUser("reader", "example", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spaces.Get(user)
	if err != nil {
		t.Fatal(err)
	}
	feed, _, err := sp.DB.UpsertFeed("https://private.example/rss", "Private", "", "", "", LevelRegular)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.DB.UpsertPosts(feed.ID, []Post{{GUID: "private", Title: "Private topic"}}); err != nil {
		t.Fatal(err)
	}
	week := rankWeek(time.Date(2027, 1, 3, 23, 59, 0, 0, time.UTC))
	if week.Format(time.DateOnly) != "2026-12-28" {
		t.Fatalf("wrong week: %v", week)
	}
	check := func(want int) {
		t.Helper()
		if err := sampleRanking(sp, week); err != nil {
			t.Fatal(err)
		}
		pending := map[string]*rankTotals{"2026-12-28": {}}
		if err := collectRankSamples(sp.DBPath, pending); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := sp.DB.sql.QueryRow(`SELECT count(*) FROM rank_samples`).Scan(&n); err != nil || n != want || pending["2026-12-28"].accounts != want {
			t.Fatalf("sample count %d, expected %d: %v", n, want, err)
		}
	}
	check(0)
	if err := sp.DB.setRankConsent(true); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(1)
	var raw string
	if err := sp.DB.sql.QueryRow(`SELECT summary FROM rank_samples`).Scan(&raw); err != nil || strings.Contains(strings.ToLower(raw), "private") {
		t.Fatalf("unexpected sample %q: %v", raw, err)
	}
	if err := sp.DB.setRankConsent(false); err != nil {
		t.Fatal(err)
	}
	check(0)
	spaces.CloseUser(user.ID)
	if ok, err := sys.DeleteUser(user.ID); !ok || err != nil {
		t.Fatal("could not remove account", err)
	}
	replacement, err := sys.CreateUser("reader", "example", RoleMember)
	if err != nil || replacement.DBFilename == user.DBFilename {
		t.Fatal("reused username must have a separate DB", err)
	}
}

func TestClosedRankReports(t *testing.T) {
	dir := t.TempDir()
	sys, err := OpenSystemDB(filepath.Join(dir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	spaces, err := NewSpaceManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer spaces.CloseAll()
	s := &Server{sysDB: sys, spaces: spaces}
	week := rankWeek(time.Now())
	// One report at both thresholds, one short on accounts, one short on
	// picks, and one still open. No credentials or network needed.
	for i := 1; i <= minAccounts; i++ {
		name := fmt.Sprintf("reader%d", i)
		if _, err := sys.sql.Exec(`INSERT INTO users(username,password_hash,role,db_filename,created_at) VALUES(?,'','member',?,'')`, name, name+".db"); err != nil {
			t.Fatal(err)
		}
		sp, err := spaces.Get(User{ID: int64(i), DBFilename: name + ".db"})
		if err != nil {
			t.Fatal(err)
		}
		if err := sp.DB.setRankConsent(true); err != nil {
			t.Fatal(err)
		}
		if err := sp.DB.UpdateSetting("share_outcomes", "true"); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.DB.sql.Exec(`INSERT INTO outcome_samples VALUES(?,?,?,5,4,3,1,1,0)`, week.AddDate(0, 0, -7).Format(time.DateOnly), rankingVersion, 10+topic); err != nil {
			t.Fatal(err)
		}
		for ago, n := range []int{20, 5, 20, 4} {
			if ago == 2 && i == minAccounts {
				continue
			}
			d := rankDiagnostics{Picks: n, Sources: 3, Funnel: candidateFunnel{Eligible: n}, Trained: i <= 4}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sp.DB.sql.Exec(`INSERT INTO rank_samples VALUES(?,?,?)`, week.AddDate(0, 0, -7*ago).Format(time.DateOnly), rankingVersion, string(raw)); err != nil {
				t.Fatal(err)
			}
		}
	}
	reports, err := s.rankReports(week)
	if err != nil || len(reports) != reportWeeks || reports[0].Week != week.AddDate(0, 0, -7).Format(time.DateOnly) {
		t.Fatalf("unexpected reporting window: %+v, %v", reports, err)
	}
	if r := reports[0].Rates; r == nil || r.Trained != 20 || r.Distinct != 60 || reports[1].Rates != nil || reports[2].Rates != nil {
		t.Fatalf("unexpected release: %+v", r)
	}
	if rows := reports[0].Rates.Outcomes; len(rows) != 1 || rows[0].Label != "Led by topic" || rows[0].Meaningful != 60 {
		t.Fatalf("unexpected outcome report: %+v", rows)
	}
	if err := spaces.spaces[1].DB.setRankConsent(false); err != nil {
		t.Fatal(err)
	}
	again, err := s.rankReports(week)
	if err != nil || !reflect.DeepEqual(reports, again) {
		t.Fatal("closed release changed after opt-out", err)
	}
}
