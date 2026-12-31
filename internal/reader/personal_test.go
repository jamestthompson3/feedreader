package reader

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestSparsePreferences(t *testing.T) {
	now := time.Now().UTC()
	p := Post{Title: "SQLite indexes", Author: "Ada", WordCount: 800, State: PostInProgress}
	cfg := AlgorithmConfig{EngagementSlider: .6}
	fit := func() *ContentClassifier { return NewContentClassifier().fitProfile([]Post{p}, cfg, now) }
	if fit().IsTrained() {
		t.Fatal("bare open trained the model")
	}
	p.ReadProgress = 1
	if fit().IsTrained() {
		t.Fatal("instant scroll trained the model")
	}
	p.ReadSeconds = 120
	p.OpenedAt = strPtr(now.Format(time.RFC3339))
	fresh := fit()
	p.OpenedAt = strPtr(now.AddDate(0, 0, -150).Format(time.RFC3339))
	if fresh.Predict(p).Score <= fit().Predict(p).Score || fresh.profile.authors["ada"] <= 0 || fresh.profile.formats["medium"] <= 0 {
		t.Fatal("missing depth, decay or affinities")
	}
	if fresh.Predict(Post{Title: "Ceramic glazes"}).Score != 0 {
		t.Fatal("unmatched article is not neutral")
	}
	cfg.EngagementSlider = 0
	if fit().IsTrained() {
		t.Fatal("explicit mode used history")
	}
	cfg.InterestTopics = "AI, 日本語, Go"
	if fit().Predict(Post{Title: "日本語 AI Go"}).Score < .5 {
		t.Fatal("explicit interests should work immediately")
	}
	p.Rating = -1
	if fit().Predict(p).Score >= 0 {
		t.Fatal("negative feedback ignored")
	}
}

func TestLocalContextEmbedding(t *testing.T) {
	posts := []Post{{Title: "Luthier maple bridge"}, {Title: "Violin maple bridge"}, {Title: "Traffic roads highway"}}
	cfg := AlgorithmConfig{InterestTopics: "luthier", Semantics: true}
	m := NewContentClassifier().fitProfile(posts, cfg, time.Now())
	if m.Predict(Post{Title: "Violin"}).Score < .2 || m.Predict(Post{Title: "Traffic"}).Score != 0 {
		t.Fatal("shared context not recognized")
	}
	if NewContentClassifier().Fit(posts, 0, "luthier").Predict(Post{Title: "Violin"}).Score != 0 {
		t.Fatal("semantics should be opt-in")
	}
}

func tempReader(t *testing.T) *UserSpace {
	t.Helper()
	db, err := OpenDB(filepath.Join(t.TempDir(), "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &UserSpace{DB: db}
}

func TestLearningBoundary(t *testing.T) {
	sp := tempReader(t)
	feed, _, err := sp.DB.UpsertFeed("https://test.invalid", "test", "", "", "", LevelRegular)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sp.DB.UpsertPosts(feed.ID, []Post{{GUID: "x", Title: "Databases"}}); err != nil {
		t.Fatal(err)
	}
	progress := 1.0
	if _, err = sp.DB.TransitionPostReading(1, true, &progress, 90); err != nil {
		t.Fatal(err)
	}
	if _, err = sp.DB.SetPostSaved(1, true); err != nil {
		t.Fatal(err)
	}
	if _, err = sp.DB.SetPostRating(1, 1); err != nil {
		t.Fatal(err)
	}
	trained := func(want bool) {
		t.Helper()
		in, err := loadRankingInput(sp)
		if err != nil || in.classifier.IsTrained() != want {
			t.Fatalf("trained should be %t: %v", want, err)
		}
	}
	trained(true)
	on, off := true, false
	if err = sp.DB.changeLearning(learningOptions{Reset: true, Reading: &off}); err != nil {
		t.Fatal(err)
	}
	trained(false)
	if _, err = sp.DB.TransitionPostReading(1, true, &progress, 90); err != nil {
		t.Fatal(err)
	}
	if err = sp.DB.changeLearning(learningOptions{Reading: &on}); err != nil {
		t.Fatal(err)
	}
	trained(false)
	p, err := sp.DB.GetPost(1)
	if err != nil || p.SavedAt == nil || p.Rating != 1 || p.ReadSeconds != 180 {
		t.Fatalf("reset changed library: %v %v", p, err)
	}
	if _, err = sp.DB.TransitionPostReading(1, true, &progress, 15); err != nil {
		t.Fatal(err)
	}
	trained(true)
}

func TestExplorationAndDiversity(t *testing.T) {
	var feeds []Feed
	var posts []Post
	for i := int64(1); i <= 24; i++ {
		feeds = append(feeds, Feed{ID: i, Level: LevelRegular})
		posts = append(posts, Post{ID: i, FeedID: i, Title: fmt.Sprintf("Story number %d", i), URL: fmt.Sprintf("https://example.org/%d", i)})
	}
	posts[1].URL = posts[0].URL + "#copy"
	posts[2].Title = posts[0].Title
	for _, budget := range []float64{0, .35, .6} {
		cfg := AlgorithmConfig{MaxPerBlog: 1, Serendipity: budget}
		list := BuildChefsChoice(feeds, posts, nil, cfg, nil, 20)
		urls, titles := map[string]bool{}, map[string]bool{}
		surprises, wild := 0, 0
		for _, p := range list {
			if urls[storyURL(p.URL)] || titles[p.Title] {
				t.Fatal("duplicate story")
			}
			urls[storyURL(p.URL)] = true
			titles[p.Title] = true
			if p.Strategy != "familiar" {
				surprises++
			}
			if p.Strategy == "wildcard" {
				wild++
			}
		}
		if len(list) != 20 || surprises != int(20*budget) || (budget > 0 && wild == 0) {
			t.Fatalf("budget %v: %d picks %d surprises %d wild", budget, len(list), surprises, wild)
		}
	}
	cfg := AlgorithmConfig{MaxPerBlog: 1, Serendipity: .6}
	if n := len(BuildChefsChoice(feeds[:1], posts, nil, cfg, nil, 20)); n != 1 {
		t.Fatalf("limited inventory: %d", n)
	}
}
