package reader

import (
	"testing"
	"time"
)

func TestDiscoveryReservation(t *testing.T) {
	sp := tempReader(t)
	now := time.Now().UTC()
	input := &rankingInput{classifier: NewContentClassifier().Fit(nil, 0, ""), cfg: AlgorithmConfig{DiscoveryPerDay: 1}, feedback: map[string]DiscoveryFeedback{}}
	feeds := []Feed{{ID: 1, Level: LevelPool}}
	pool := []Post{{ID: 1, FeedID: 1, Title: "Moss", URL: "https://moss.example/", FetchedAt: now.Format(time.RFC3339)}, {ID: 2, FeedID: 1, Title: "Algae", URL: "https://algae.example/", FetchedAt: now.Format(time.RFC3339)}}
	choose := func(at time.Time, feeds []Feed, n int) []Post {
		t.Helper()
		picks, err := sp.DB.dailyDiscovery(at, input, feeds, pool, nil)
		if err != nil || len(picks) != n {
			t.Fatalf("got %+v, want %d, %v", picks, n, err)
		}
		return picks
	}
	first := choose(now, feeds, 1)[0]
	choose(now, nil, 0)
	input.feedback[first.URL] = DiscoveryFeedback{Status: "dismissed"}
	choose(now, feeds, 0)
	choose(now.AddDate(0, 0, 1), feeds, 1)
	input.cfg.DiscoveryPerDay = 0
	choose(now.AddDate(0, 0, 1), feeds, 0)
}

func TestShadowAndAdaptiveExploration(t *testing.T) {
	sp := tempReader(t)
	f, _, err := sp.DB.UpsertFeed("https://example.org/feed", "A", "", "", "", LevelRegular)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err = sp.DB.UpsertPosts(f.ID, []Post{{GUID: "a", Title: "Ceramics", PublishedAt: strPtr(now.Format(time.RFC3339))}, {GUID: "b", Title: "SQLite indexes", PublishedAt: strPtr(now.AddDate(0, 0, -1).Format(time.RFC3339))}}); err != nil {
		t.Fatal(err)
	}
	if err = sp.DB.UpdateSetting("interest_topics", "SQLite indexes"); err != nil {
		t.Fatal(err)
	}
	if err = sp.DB.UpdateSetting("serendipity", "0"); err != nil {
		t.Fatal(err)
	}
	d, err := diagnose(sp)
	if err != nil || d.ShadowChanged != 2 || d.Signals[topic].Changed != 2 {
		t.Fatalf("expected topic-driven reversal vs baseline: %+v, %v", d, err)
	}
	p := selectionPolicy{}
	p.trials[adjacent], p.trials[neglected], p.wins[neglected] = 20, 20, 18
	var used [strategyCount]int
	available := [strategyCount]bool{adjacent: true, neglected: true}
	if p.nextStrategy(used, available) != adjacent {
		t.Fatal("control adapted")
	}
	p.adaptive = true
	if p.nextStrategy(used, available) != neglected {
		t.Fatal("did not adapt")
	}
	available[wildcard] = true
	if p.nextStrategy(used, available) != wildcard {
		t.Fatal("lost wildcard floor")
	}
}
