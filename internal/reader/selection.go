package reader

import (
	"math"
	"strings"
	"time"
)

const (
	familiar = iota
	adjacent
	neglected
	wildcard
	poolStrategy
	strategyCount
)

var strategies = [strategyCount]string{"familiar", "adjacent", "neglected", "wildcard", "discovery"}

type selectionPolicy struct {
	budget       float64
	seen         map[int64]int
	wins, trials [strategyCount]int
	adaptive     bool
}

func (d *DB) policy(settings map[string]string, cfg AlgorithmConfig, now time.Time) (*selectionPolicy, error) {
	pol := &selectionPolicy{budget: min(.6, clamp01(cfg.Serendipity)), seen: map[int64]int{}, adaptive: settings["experiment"] != "fixed"}
	if settings["learn_exposure"] != "true" || cfg.EngagementSlider == 0 {
		return pol, nil
	}
	rows, err := d.sql.Query(`SELECT post,pool,strategy,(success OR liked OR subscribed),saved,dismissed FROM rank_views WHERE day>=?`, retentionDay(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var strategy int
		var pool, read, saved, dismissed bool
		if err := rows.Scan(&id, &pool, &strategy, &read, &saved, &dismissed); err != nil {
			return nil, err
		}
		if pool || strategy < 0 || strategy >= strategyCount {
			continue
		}
		pol.trials[strategy]++
		if (read || saved) && !dismissed {
			pol.wins[strategy]++
		} else {
			pol.seen[id]++
		}
	}
	return pol, rows.Err()
}

func (m *tasteProfile) candidate(p Post, feed Feed, cfg AlgorithmConfig, age float64, day string, cap int) rankCandidate {
	pred := m.predict(p)
	author, format := authorKey(p), formatKey(p)
	s := rankSignals{
		freshness: .9 * clamp01(cfg.RecencyWeight) * math.Exp(-age/12),
		topic:     pred.parts.long, recent: pred.parts.recent, session: pred.parts.session,
		semantic: .3 * pred.semantic,
		ratings:  .35 * math.Tanh(m.ratings[p.FeedID]/3),
		reading:  .3 * math.Tanh(m.reading[p.FeedID]/3),
		writer:   .23 * math.Tanh(m.authors[author]/3),
		medium:   .09 * math.Tanh(m.formats[format]/6),
		fatigue:  -.12 * float64(min(3, max(0, cfg.Policy.seen[p.ID]-1))),
	}
	if feed.Level == LevelPinned {
		s[priority] = .35
	}
	if feed.Level == LevelQuiet {
		s[priority] = -.25
	}
	p.PickReason = explainPick(s[ratings], s[reading], pred.Score, pred.PositiveTerms, feed.Level, age, cfg.EngagementSlider, false)
	if s[writer] > .1 {
		p.PickReason = "A writer you enjoy"
	}
	if pred.semantic > .4 {
		p.PickReason = "Related ideas in your library"
	}
	p.ContentScore = &pred.Score
	p.PositiveTerms, p.NegativeTerms = pred.PositiveTerms, pred.NegativeTerms
	p.Strategy = strategies[familiar]
	c := rankCandidate{post: p, signals: s, cap: cap, author: author, url: storyURL(p.URL), title: strings.ToLower(strings.TrimSpace(p.Title)), jitter: dailyJitter(p.ID, day)}
	c.words = words(p.Title + " " + strings.Join(p.Tags, " "))
	c.words = c.words[:min(20, len(c.words))]
	if pred.Score >= -.05 && s[fatigue] == 0 && s[writer] >= 0 && p.State != PostInProgress && p.SavedAt == nil && p.Rating == 0 {
		c.eligible[adjacent] = pred.Score > .05 && pred.Score < .75 && s[reading]+s[ratings] < .15
		c.eligible[neglected] = s[reading] == 0 && s[ratings] == 0 && feed.Level != LevelPinned
		c.eligible[wildcard] = pred.Score < .12 && s[reading]+s[ratings] <= .05 && feed.Level != LevelPinned
	}
	return c
}

func storyURL(raw string) string {
	base, _, _ := strings.Cut(strings.TrimSpace(raw), "#")
	return strings.TrimSuffix(base, "/")
}

// Weighted fair rotation with a smoothed success rate and a nonzero floor.
// Reserve a wildcard even if historical data favors only safe exploration.
func (p *selectionPolicy) nextStrategy(used [strategyCount]int, available [strategyCount]bool) int {
	if used[wildcard] == 0 && available[wildcard] {
		return wildcard
	}
	best, high := familiar, 0.0
	for k := adjacent; k <= wildcard; k++ {
		if !available[k] {
			continue
		}
		weight := [strategyCount]float64{0, 3, 2, 1, 0}[k]
		if p.adaptive {
			weight *= .25 + float64(2+p.wins[k])/float64(4+p.trials[k])
		}
		if value := weight / float64(1+used[k]); value > high {
			best, high = k, value
		}
	}
	return best
}

type slate struct {
	counts                       map[int64]int
	urls, titles, authors, words map[string]bool
	taken                        []bool
	used                         [strategyCount]int
}

func (l *slate) fits(i int, c *rankCandidate) bool {
	return !l.taken[i] && l.counts[c.post.FeedID] < c.cap && !l.urls[c.url] && !l.titles[c.title]
}

func (l *slate) add(i int, c *rankCandidate, k int) {
	l.used[k]++
	l.taken[i] = true
	l.counts[c.post.FeedID]++
	if c.url != "" {
		l.urls[c.url] = true
	}
	if c.title != "" {
		l.titles[c.title] = true
	}
	if c.author != "" {
		l.authors[c.author] = true
	}
	for _, word := range c.words {
		l.words[word] = true
	}
}

func (l *slate) penalty(c *rankCandidate) float64 {
	var common float64
	for _, word := range c.words {
		if l.words[word] {
			common++
		}
	}
	v := .45*common/float64(max(1, len(c.words))) + .14*float64(l.counts[c.post.FeedID])
	if l.authors[c.author] {
		v += .22
	}
	return v
}

func (l *slate) available(cands []rankCandidate) [strategyCount]bool {
	var available [strategyCount]bool
	for i := range cands {
		if !l.fits(i, &cands[i]) {
			continue
		}
		for k := adjacent; k <= wildcard; k++ {
			available[k] = available[k] || cands[i].eligible[k]
		}
	}
	return available
}

func (l *slate) best(cands []rankCandidate, k, omit int) (int, rankSignals) {
	best, high := -1, math.Inf(-1)
	var winning rankSignals
	strength := [strategyCount]float64{adjacent: .25, neglected: .25, wildcard: .85}[k]
	for i := range cands {
		c := &cands[i]
		if !l.fits(i, c) || (k != familiar && !c.eligible[k]) {
			continue
		}
		s := c.signals
		s[diversity], s[surprise] = -l.penalty(c), strength*c.jitter
		if omit < signalCount {
			s[omit] = 0
		}
		if score := s.total(); score > high+1e-9 {
			best, high, winning = i, score, s
		}
	}
	return best, winning
}

func (c *rankCandidate) explain(k int, winning rankSignals) {
	c.signals = winning
	c.post.PickScore = math.Round(winning.total()*1000) / 1000
	c.post.Strategy = strategies[k]
	// Only the strongest positive component, not the individual scores,
	// enters a separate, fixed outcome marginal. Zero means no driver.
	var strongest float64
	for signal, contribution := range winning {
		if contribution > strongest {
			strongest, c.post.driver = contribution, signal+1
		}
	}
	if k != familiar {
		c.post.PickReason = [strategyCount]string{"", "Nearby interest", "Overlooked source", "Wild card", ""}[k]
	}
}

func (p *selectionPolicy) selectList(cands []rankCandidate, limit, omit int) []int {
	l := slate{counts: map[int64]int{}, urls: map[string]bool{}, titles: map[string]bool{}, authors: map[string]bool{}, words: map[string]bool{}, taken: make([]bool, len(cands))}
	var selected []int
	budget := p.budget
	if omit == surprise {
		budget = 0
	}
	for pos := 0; pos < limit; pos++ {
		k := familiar
		if math.Round(float64(pos+1)*budget) > math.Round(float64(pos)*budget) {
			k = p.nextStrategy(l.used, l.available(cands))
		}
		best, winning := l.best(cands, k, omit)
		if best < 0 {
			break
		}
		c := &cands[best]
		l.add(best, c, k)
		selected = append(selected, best)
		if omit == signalCount {
			c.explain(k, winning)
		}
	}
	return selected
}
