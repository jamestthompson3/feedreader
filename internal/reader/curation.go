package reader

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var nonWordCleanRe = regexp.MustCompile(`[^a-zA-Z0-9\s'-]`)

func FormatRuleLabel(r FilterRule) string {
	if r.Field == "word_count" {
		sym := ">"
		if r.Operator == "lt" {
			sym = "<"
		}
		return fmt.Sprintf("words %s %s", sym, r.Value)
	}
	opLabel := "doesn't contain"
	if r.Operator == "contains" {
		opLabel = "contains"
	}
	return fmt.Sprintf(`%s %s "%s"`, r.Field, opLabel, r.Value)
}

func RuleMatchesPost(p Post, r FilterRule) bool {
	val := strings.TrimSpace(r.Value)
	if val == "" {
		return false
	}
	if r.Field == "word_count" {
		threshold, err := strconv.Atoi(val)
		if err != nil {
			return false
		}
		if r.Operator == "lt" {
			return p.WordCount < threshold
		}
		return p.WordCount > threshold
	}
	valLower := strings.ToLower(val)
	if r.Field == "tag" {
		matched := false
		for _, t := range p.Tags {
			if strings.Contains(strings.ToLower(t), valLower) {
				matched = true
				break
			}
		}
		if r.Operator == "contains" {
			return matched
		}
		return !matched
	}

	haystack := strings.ToLower(p.Title)
	if r.Field == "author" {
		haystack = strings.ToLower(p.Author)
	}
	matched := strings.Contains(haystack, valLower)
	if r.Operator == "contains" {
		return matched
	}
	return !matched
}

func EvaluateRules(p Post, rules []FilterRule) []MatchedRule {
	var out []MatchedRule
	for _, r := range rules {
		if RuleMatchesPost(p, r) {
			out = append(out, MatchedRule{ID: r.ID, Label: FormatRuleLabel(r)})
		}
	}
	return out
}

type RuleSuggestion struct {
	FeedID    int64  `json:"feed_id"`
	Signature string `json:"signature"`
	Field     string `json:"field"`
	Operator  string `json:"operator"`
	Value     string `json:"value"`
	Count     int    `json:"count"`
	Message   string `json:"message"`
}

func SuggestRulesForFeed(feedID int64, posts []Post, existingRules []FilterRule, dismissed map[string]bool) []RuleSuggestion {
	var disliked []Post
	for _, p := range posts {
		if p.Rating == -1 || p.State == PostDismissed {
			disliked = append(disliked, p)
		}
	}
	if len(disliked) < 2 {
		return []RuleSuggestion{}
	}

	existingSigs := map[string]bool{}
	for _, r := range existingRules {
		existingSigs[fmt.Sprintf("%s:%s:%s", r.Field, r.Operator, strings.ToLower(r.Value))] = true
	}

	suggestions := []RuleSuggestion{}

	phraseCounts := map[string]int{}
	phraseDisplay := map[string]string{}
	for _, p := range disliked {
		seen := map[string]bool{}
		for _, phrase := range extractCandidatePhrases(p.Title) {
			key := strings.ToLower(phrase)
			if !seen[key] {
				seen[key] = true
				phraseCounts[key]++
				if _, ok := phraseDisplay[key]; !ok {
					phraseDisplay[key] = phrase
				}
			}
		}
	}

	type phraseCand struct {
		count    int
		isBigram bool
		key      string
	}
	var cands []phraseCand
	for k, cnt := range phraseCounts {
		if cnt >= 2 {
			cands = append(cands, phraseCand{count: cnt, isBigram: strings.Contains(k, " "), key: k})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].count != cands[j].count {
			return cands[i].count > cands[j].count
		}
		if cands[i].isBigram != cands[j].isBigram {
			return cands[i].isBigram
		}
		return cands[i].key < cands[j].key
	})
	for _, c := range cands {
		sig := "title:contains:" + c.key
		if existingSigs[sig] || dismissed[sig] {
			continue
		}
		disp := phraseDisplay[c.key]
		suggestions = append(suggestions, RuleSuggestion{
			FeedID:    feedID,
			Signature: sig,
			Field:     "title",
			Operator:  "contains",
			Value:     disp,
			Count:     c.count,
			Message:   fmt.Sprintf(`You've dismissed/☹-ed %d posts with "%s" in the title. Filter those?`, c.count, disp),
		})
		break
	}

	shortDisliked := 0
	for _, p := range disliked {
		if p.WordCount > 0 && p.WordCount < 350 {
			shortDisliked++
		}
	}
	otherCount, otherWords := 0, 0
	for _, p := range posts {
		if p.Rating >= 0 && p.State != PostDismissed && p.WordCount > 0 {
			otherCount++
			otherWords += p.WordCount
		}
	}
	sigShort := "word_count:lt:350"
	if shortDisliked >= 2 && otherCount > 0 && float64(otherWords)/float64(otherCount) >= 500 && !existingSigs[sigShort] && !dismissed[sigShort] {
		suggestions = append(suggestions, RuleSuggestion{
			FeedID:    feedID,
			Signature: sigShort,
			Field:     "word_count",
			Operator:  "lt",
			Value:     "350",
			Count:     shortDisliked,
			Message:   fmt.Sprintf("You've dismissed %d short posts (< 350 words) here. Filter short posts?", shortDisliked),
		})
	}
	return suggestions
}

func extractCandidatePhrases(title string) []string {
	clean := nonWordCleanRe.ReplaceAllString(title, " ")
	rawWords := strings.Fields(clean)
	var words []string
	for _, w := range rawWords {
		if len(w) >= 3 {
			words = append(words, w)
		}
	}
	var out []string
	for i := 0; i+1 < len(words); i++ {
		if stopwords[strings.ToLower(words[i])] && stopwords[strings.ToLower(words[i+1])] {
			continue
		}
		out = append(out, words[i]+" "+words[i+1])
	}
	for _, w := range words {
		if len(w) >= 4 && !stopwords[strings.ToLower(w)] {
			out = append(out, w)
		}
	}
	return out
}

// -----------------------------------------------------------------------------
// Views: Hybrid Menu, Shelf, Chef's Choice, Prolific Groups, Discovery
// -----------------------------------------------------------------------------

type MenuBlog struct {
	Feed
	EffectiveLastPublishedAt *string `json:"effective_last_published_at"`
	Posts                    []Post  `json:"posts"`
	FilteredCount            int     `json:"filtered_count"`
}

type MenuView struct {
	Pinned  []MenuBlog `json:"pinned"`
	Regular []MenuBlog `json:"regular"`
	Quiet   []MenuBlog `json:"quiet"`
}

func BuildMenuView(
	feeds []Feed,
	postsByFeed map[int64][]Post,
	rulesByFeed map[int64][]FilterRule,
	postsPerBlog int,
	unreadOnly bool,
	classifier *ContentClassifier,
) MenuView {
	mv := MenuView{Pinned: []MenuBlog{}, Regular: []MenuBlog{}, Quiet: []MenuBlog{}}
	for _, feed := range feeds {
		if !feed.Level.VisibleInMenu() {
			continue
		}
		rules := rulesByFeed[feed.ID]
		visible := []Post{}
		filteredCount := 0
		for _, p := range postsByFeed[feed.ID] {
			if len(EvaluateRules(p, rules)) > 0 {
				filteredCount++
				continue
			}
			if unreadOnly && p.State != PostUnread {
				continue
			}
			if len(visible) < postsPerBlog {
				if classifier != nil && classifier.IsTrained() {
					pred := classifier.Predict(p)
					sc := math.Round(pred.Score*1000) / 1000
					p.ContentScore = &sc
					p.PositiveTerms = pred.PositiveTerms
					p.NegativeTerms = pred.NegativeTerms
				}
				visible = append(visible, p)
			}
		}

		effLast := feed.LastPublishedAt
		if len(visible) > 0 {
			ts := postTimestamp(visible[0])
			effLast = &ts
		}
		mb := MenuBlog{
			Feed:                     feed,
			EffectiveLastPublishedAt: effLast,
			Posts:                    visible,
			FilteredCount:            filteredCount,
		}
		mb.RuleCount = len(rules)
		switch feed.Level {
		case LevelPinned:
			mv.Pinned = append(mv.Pinned, mb)
		case LevelQuiet:
			mv.Quiet = append(mv.Quiet, mb)
		default:
			mv.Regular = append(mv.Regular, mb)
		}
	}

	sortMenu := func(list []MenuBlog) {
		sort.Slice(list, func(i, j int) bool {
			ti, tj := "", ""
			if list[i].EffectiveLastPublishedAt != nil {
				ti = *list[i].EffectiveLastPublishedAt
			}
			if list[j].EffectiveLastPublishedAt != nil {
				tj = *list[j].EffectiveLastPublishedAt
			}
			if ti != tj {
				return ti > tj
			}
			return strings.ToLower(list[i].Title) < strings.ToLower(list[j].Title)
		})
	}
	sortMenu(mv.Pinned)
	sortMenu(mv.Regular)
	sortMenu(mv.Quiet)
	return mv
}

type ShelfBucket struct {
	Name  string `json:"name"`
	Feeds []Feed `json:"feeds"`
}

func BuildShelfView(feeds []Feed, postsByFeed map[int64][]Post) []ShelfBucket {
	buckets := map[string][]Feed{}
	hasAnyReading := false
	for _, plist := range postsByFeed {
		for _, p := range plist {
			if p.State == PostInProgress || p.State == PostRead || p.Rating != 0 {
				hasAnyReading = true
				break
			}
		}
		if hasAnyReading {
			break
		}
	}

	for _, f := range feeds {
		if !f.Level.VisibleInShelf() {
			continue
		}
		opened, liked := 0, 0
		progSum := 0.0
		for _, p := range postsByFeed[f.ID] {
			if p.State == PostInProgress || p.State == PostRead {
				opened++
				progSum += p.ReadProgress
			}
			if p.Rating == 1 {
				liked++
			}
		}
		avgProg := 0.0
		if opened > 0 {
			avgProg = progSum / float64(opened)
		}
		switch {
		case f.Level == LevelPinned:
			buckets["Pinned"] = append(buckets["Pinned"], f)
		case f.Level == LevelBookmark:
			buckets["Bookmarks"] = append(buckets["Bookmarks"], f)
		case opened >= 2 || liked >= 1 || avgProg >= 0.5:
			buckets["Often Read"] = append(buckets["Often Read"], f)
		case f.Level == LevelQuiet || (hasAnyReading && opened == 0):
			buckets["Rarely Read"] = append(buckets["Rarely Read"], f)
		default:
			buckets["Sometimes"] = append(buckets["Sometimes"], f)
		}
	}

	order := []string{"Pinned", "Often Read", "Sometimes", "Rarely Read", "Bookmarks"}
	out := []ShelfBucket{}
	for _, name := range order {
		items := buckets[name]
		if len(items) == 0 {
			continue
		}
		sort.Slice(items, func(i, j int) bool {
			return strings.ToLower(items[i].Title) < strings.ToLower(items[j].Title)
		})
		out = append(out, ShelfBucket{Name: name, Feeds: items})
	}
	return out
}

type AlgorithmConfig struct {
	EngagementSlider float64
	RecencyWeight    float64
	Serendipity      float64
	MaxPerBlog       int
	DiscoveryPerDay  int
	InterestTopics   string
}

func BuildChefsChoice(
	feeds []Feed,
	allPosts []Post,
	rulesByFeed map[int64][]FilterRule,
	cfg AlgorithmConfig,
	classifier *ContentClassifier,
	limit int,
) []Post {
	slider := clamp01(cfg.EngagementSlider)
	recW := clamp01(cfg.RecencyWeight)
	serend := math.Max(0, math.Min(0.6, cfg.Serendipity))
	capPerBlog := max(1, min(5, cfg.MaxPerBlog))

	feedMap := map[int64]Feed{}
	for _, f := range feeds {
		feedMap[f.ID] = f
	}
	if classifier == nil {
		classifier = NewContentClassifier().Fit(allPosts, slider, cfg.InterestTopics)
	}

	feedExp := map[int64][]float64{}
	feedImp := map[int64][]float64{}
	feedOpened := map[int64]int{}

	for _, p := range allPosts {
		if p.Rating == 1 {
			feedExp[p.FeedID] = append(feedExp[p.FeedID], 1.0)
		} else if p.Rating == -1 && p.State != PostDismissed {
			feedExp[p.FeedID] = append(feedExp[p.FeedID], -0.35)
		}
		if p.State == PostInProgress || p.State == PostRead {
			feedOpened[p.FeedID]++
			imp := math.Min(1.0, 0.25+0.55*p.ReadProgress+0.20*math.Min(1.0, p.ReadSeconds/120.0))
			feedImp[p.FeedID] = append(feedImp[p.FeedID], imp)
		}
	}

	now := time.Now().UTC()
	dayKey := now.Format("2006-01-02")
	rates := prolificFeedRates(allPosts, now)

	type scoredPost struct {
		score float64
		post  Post
	}
	var cands []scoredPost

	for _, p := range allPosts {
		feed, ok := feedMap[p.FeedID]
		if !ok || !feed.Level.VisibleInChefsChoice() {
			continue
		}
		if p.Rating == -1 || p.State == PostDismissed || p.State == PostRead || p.ReadProgress >= 0.85 {
			continue
		}
		if len(EvaluateRules(p, rulesByFeed[p.FeedID])) > 0 {
			continue
		}

		expF := smoothedAvg(feedExp[p.FeedID], 1.5)
		impF := smoothedAvg(feedImp[p.FeedID], 2.0)
		feedAff := (1.0-slider)*expF + slider*impF

		pred := classifier.Predict(p)
		aff := feedAff
		if classifier.IsTrained() {
			aff = 0.75*pred.Score + 0.25*feedAff
		}

		age := ageDays(postTimestamp(p), now)
		recency := math.Exp(-age / 12.0)

		surpriseBoost := 0.0
		if serend > 0 && feedOpened[p.FeedID] <= 1 && rates[p.FeedID] < 3.0 && pred.Score >= -0.05 {
			surpriseBoost = serend * (0.45 + 0.85*dailyJitter(p.ID, dayKey))
		}

		levelBoost := 0.0
		if feed.Level == LevelPinned {
			levelBoost = 0.35
		} else if feed.Level == LevelQuiet {
			levelBoost = -0.25
		}

		score := (recW*0.9)*recency + 1.35*aff + surpriseBoost + levelBoost
		sc := math.Round(pred.Score*1000) / 1000
		p.PickScore = math.Round(score*1000) / 1000
		p.PickReason = explainPick(expF, impF, pred.Score, pred.PositiveTerms, feed.Level, age, slider, surpriseBoost >= 0.22 && pred.Score < 0.25)
		p.ContentScore = &sc
		p.PositiveTerms = pred.PositiveTerms
		p.NegativeTerms = pred.NegativeTerms
		cands = append(cands, scoredPost{score: score, post: p})
	}

	sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })

	chosen := []Post{}
	perFeed := map[int64]int{}
	for _, c := range cands {
		fid := c.post.FeedID
		fCap := capPerBlog
		if rates[fid] >= 3.0 {
			fCap = 1
		}
		if perFeed[fid] >= fCap {
			continue
		}
		perFeed[fid]++
		chosen = append(chosen, c.post)
		if len(chosen) >= limit {
			break
		}
	}
	return chosen
}

type ProlificGroup struct {
	FeedID       int64   `json:"feed_id"`
	FeedTitle    string  `json:"feed_title"`
	FeedSiteURL  string  `json:"feed_site_url"`
	PostsPerWeek float64 `json:"posts_per_week"`
	Posts        []Post  `json:"posts"`
}

func BuildProlificGroups(
	feeds []Feed,
	allPosts []Post,
	rulesByFeed map[int64][]FilterRule,
	excludeIDs map[int64]bool,
	classifier *ContentClassifier,
) []ProlificGroup {
	now := time.Now().UTC()
	rates := prolificFeedRates(allPosts, now)
	feedMap := map[int64]Feed{}
	for _, f := range feeds {
		feedMap[f.ID] = f
	}

	grouped := map[int64][]Post{}
	for _, p := range allPosts {
		if rates[p.FeedID] < 2.0 || excludeIDs[p.ID] {
			continue
		}
		feed, ok := feedMap[p.FeedID]
		if !ok || !feed.Level.VisibleInChefsChoice() {
			continue
		}
		if p.State != PostUnread || p.Rating == -1 {
			continue
		}
		if len(EvaluateRules(p, rulesByFeed[p.FeedID])) > 0 {
			continue
		}
		if classifier != nil && classifier.IsTrained() && classifier.Predict(p).Score <= -0.35 {
			continue
		}
		if len(grouped[p.FeedID]) < 4 {
			grouped[p.FeedID] = append(grouped[p.FeedID], p)
		}
	}

	out := []ProlificGroup{}
	for fid, plist := range grouped {
		if len(plist) < 2 {
			continue
		}
		f := feedMap[fid]
		out = append(out, ProlificGroup{
			FeedID:       fid,
			FeedTitle:    f.Title,
			FeedSiteURL:  f.SiteURL,
			PostsPerWeek: rates[fid],
			Posts:        plist,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PostsPerWeek > out[j].PostsPerWeek })
	return out
}

func BuildDiscoveryPicks(
	feeds []Feed,
	allPosts []Post,
	rulesByFeed map[int64][]FilterRule,
	classifier *ContentClassifier,
	budget int,
	interestTopics string,
) []Post {
	capN := max(0, min(5, budget))
	if capN == 0 {
		return []Post{}
	}

	poolFeeds := map[int64]Feed{}
	subHosts := map[string]bool{}
	for _, f := range feeds {
		if f.Level.IsDiscoveryPool() {
			poolFeeds[f.ID] = f
		} else if h := extractHost(f.SiteURL); h != "" {
			subHosts[h] = true
		}
	}
	if len(poolFeeds) == 0 {
		return []Post{}
	}

	phrases := ParseInterestTopics(interestTopics)
	for i := range phrases {
		phrases[i] = strings.ToLower(phrases[i])
	}

	now := time.Now().UTC()
	dayKey := now.Format("2006-01-02")

	type scoredPost struct {
		score float64
		post  Post
	}
	var scored []scoredPost

	for _, p := range allPosts {
		feed, ok := poolFeeds[p.FeedID]
		if !ok || p.State != PostUnread || p.Rating == -1 {
			continue
		}
		if len(EvaluateRules(p, rulesByFeed[p.FeedID])) > 0 {
			continue
		}
		age := ageDays(postTimestamp(p), now)
		if age > 21.0 {
			continue
		}
		if h := extractHost(p.URL); h != "" && subHosts[h] {
			continue
		}

		pred := classifier.Predict(p)
		feats := ExtractContentFeatures(p)
		haystack := strings.ToLower(p.Title + " " + p.Summary + " " + strings.Join(p.Tags, " "))

		var matchedExplicit []string
		for _, ph := range phrases {
			if strings.Contains(haystack, ph) {
				matchedExplicit = append(matchedExplicit, ph)
				continue
			}
			for _, tok := range strings.Fields(ph) {
				if len(tok) >= 4 && feats[tok] > 0 {
					matchedExplicit = append(matchedExplicit, ph)
					break
				}
			}
		}

		if classifier.IsTrained() && pred.Score < -0.15 && len(matchedExplicit) == 0 {
			continue
		}

		expBoost := math.Min(1.2, 0.55*float64(len(matchedExplicit)))
		recency := math.Exp(-age / 10.0)
		score := 1.4*pred.Score + expBoost + 0.30*recency + 0.08*dailyJitter(p.ID, dayKey)

		reason := "From " + feed.Title
		if len(matchedExplicit) > 0 {
			n := min(2, len(matchedExplicit))
			reason = "Matches " + strings.Join(matchedExplicit[:n], ", ")
		} else if len(pred.PositiveTerms) > 0 {
			n := min(2, len(pred.PositiveTerms))
			reason = "Matches " + strings.Join(pred.PositiveTerms[:n], ", ")
		}

		sc := math.Round(pred.Score*1000) / 1000
		p.IsDiscovery = true
		p.DiscoverySource = feed.Title
		p.PickScore = math.Round(score*1000) / 1000
		p.PickReason = reason
		p.ContentScore = &sc
		p.PositiveTerms = pred.PositiveTerms
		p.NegativeTerms = pred.NegativeTerms
		scored = append(scored, scoredPost{score: score, post: p})
	}

	sort.Slice(scored, func(i, j int) bool { return scored[i].score > scored[j].score })

	// Per-pool diversity: at most 1 per pool on pass 1, then overflow on pass 2
	chosen := []Post{}
	seenURLs := map[string]bool{}
	usedPools := map[int64]bool{}
	var overflow []Post

	for _, sp := range scored {
		u := strings.ToLower(strings.TrimSpace(sp.post.URL))
		if u != "" && seenURLs[u] {
			continue
		}
		if u != "" {
			seenURLs[u] = true
		}
		if !usedPools[sp.post.FeedID] {
			usedPools[sp.post.FeedID] = true
			chosen = append(chosen, sp.post)
			if len(chosen) >= capN {
				break
			}
		} else {
			overflow = append(overflow, sp.post)
		}
	}
	for _, p := range overflow {
		if len(chosen) >= capN {
			break
		}
		chosen = append(chosen, p)
	}
	return chosen
}

// -----------------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------------

func postTimestamp(p Post) string {
	if p.PublishedAt != nil && *p.PublishedAt != "" {
		return *p.PublishedAt
	}
	return p.FetchedAt
}

func ageDays(isoTS string, now time.Time) float64 {
	if isoTS == "" {
		return 30.0
	}
	t, err := time.Parse(time.RFC3339, strings.Replace(isoTS, "Z", "+00:00", 1))
	if err != nil {
		return 30.0
	}
	d := now.Sub(t).Hours() / 24.0
	if d < 0 {
		return 0
	}
	return d
}

func prolificFeedRates(posts []Post, now time.Time) map[int64]float64 {
	counts := map[int64]int{}
	for _, p := range posts {
		if ageDays(postTimestamp(p), now) <= 14.0 {
			counts[p.FeedID]++
		}
	}
	out := make(map[int64]float64, len(counts))
	for fid, c := range counts {
		out[fid] = math.Round(float64(c)/2.0*10) / 10
	}
	return out
}

func dailyJitter(postID int64, dayKey string) float64 {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", dayKey, postID)))
	return float64(binary.BigEndian.Uint32(sum[:4])) / float64(0xFFFFFFFF)
}

func smoothedAvg(vals []float64, prior float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	return sum / (float64(len(vals)) + prior)
}

func explainPick(exp, imp, content float64, posTerms []string, level FeedLevel, age, slider float64, isSurprise bool) string {
	if isSurprise {
		return "Pleasant surprise"
	}
	if content >= 0.20 && len(posTerms) > 0 {
		n := min(2, len(posTerms))
		return "Topics: " + strings.Join(posTerms[:n], ", ")
	}
	if level == LevelPinned {
		return "Pinned blog"
	}
	if exp >= 0.15 && slider <= 0.7 {
		return "Matches your ★ ratings"
	}
	if imp >= 0.15 && slider >= 0.3 {
		return "You often read this blog"
	}
	if age <= 2.0 {
		return "Fresh post"
	}
	return "Recent pick"
}

func extractHost(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimPrefix(s, "www.")
}
