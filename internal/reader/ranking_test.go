package reader

import (
	"reflect"
	"testing"
	"time"
)

func TestRankingDiagnostics(t *testing.T) {
	now := time.Now().UTC()
	feeds := []Feed{{ID: 1, Level: LevelPinned}, {ID: 2, Level: LevelRegular}, {ID: 3, Level: LevelBookmark}}
	posts := []Post{
		{ID: 1, FeedID: 2, FetchedAt: now.Format(time.RFC3339)},
		{ID: 2, FeedID: 1, FetchedAt: now.Add(-48 * time.Hour).Format(time.RFC3339)},
		{ID: 3, FeedID: 1, FetchedAt: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: 4, FeedID: 3}, {ID: 5, FeedID: 1, State: PostDismissed}, {ID: 6, FeedID: 2, Title: "blocked"},
	}
	rules := map[int64][]FilterRule{2: {{Field: "title", Operator: "contains", Value: "blocked"}}}
	cfg := AlgorithmConfig{MaxPerBlog: 1, RecencyWeight: 0.45}
	var d rankDiagnostics
	picks := rankChefsChoice(feeds, posts, rules, cfg, nil, 20, &d)
	if len(picks) != 2 || picks[0].ID != 2 || picks[1].ID != 1 || !reflect.DeepEqual(picks, BuildChefsChoice(feeds, posts, rules, cfg, nil, 20)) {
		t.Fatalf("unexpected picks: %+v", picks)
	}
	if d.Funnel != (candidateFunnel{Hidden: 1, History: 1, Rules: 1, Eligible: 3}) || d.Trained || d.Sources != 2 {
		t.Fatalf("unexpected diagnostics: %+v", d)
	}
	if d.Signals[priority] != (signalDiagnostic{Active: 1, Mean: 0.175, Changed: 2}) || d.Signals[topic].Changed != 0 {
		t.Fatalf("unexpected ablations: %+v", d.Signals)
	}
}
