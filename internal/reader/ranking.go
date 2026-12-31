package reader

import (
	"math"
	"sort"
)

// Bump when the scoring policy or the meaning of a reported metric changes.
const rankingVersion = "personal-2"
const baselineVersion = "baseline-1"

const (
	freshness = iota
	topic
	ratings
	reading
	surprise
	priority
	writer
	medium
	recent
	session
	semantic
	fatigue
	diversity
	signalCount
)

type rankSignals [signalCount]float64

func (s rankSignals) total() float64 {
	var score float64
	for _, v := range s {
		score += v
	}
	return score
}

type rankCandidate struct {
	post               Post
	signals            rankSignals
	cap                int
	url, title, author string
	words              []string
	eligible           [strategyCount]bool
	jitter             float64
}

// Re-run selection, including source caps, from the same input order. Zero the
// contribution before summing so removing a signal cannot leave rounding noise.
func selectRanked(candidates []rankCandidate, limit, omit int) []int {
	type entry struct {
		index int
		score float64
	}
	order := make([]entry, len(candidates))
	for i := range candidates {
		signals := candidates[i].signals
		if omit < signalCount {
			signals[omit] = 0
		}
		order[i] = entry{i, signals.total()}
	}
	sort.Slice(order, func(i, j int) bool { return order[i].score > order[j].score })
	counts := map[int64]int{}
	var selected []int
	for _, item := range order {
		if len(selected) >= limit {
			break
		}
		c := &candidates[item.index]
		if counts[c.post.FeedID] >= c.cap {
			continue
		}
		counts[c.post.FeedID]++
		selected = append(selected, item.index)
	}
	return selected
}

type candidateFunnel struct {
	Hidden   int `json:"hidden"`
	History  int `json:"history"`
	Rules    int `json:"rules"`
	Eligible int `json:"eligible"`
}

type signalDiagnostic struct {
	Active  int     `json:"active"`
	Mean    float64 `json:"mean"`
	Changed int     `json:"changed"`
}

// Fixed numeric fields only. No posts, terms, identifiers or per-item traces.
type rankDiagnostics struct {
	Exploration   int                           `json:"exploration"`
	Requested     int                           `json:"requested"`
	ShadowChanged int                           `json:"shadow_changed"`
	ShadowSources int                           `json:"shadow_sources"`
	Funnel        candidateFunnel               `json:"funnel"`
	Trained       bool                          `json:"trained"`
	Picks         int                           `json:"picks"`
	Sources       int                           `json:"sources"`
	Saturated     int                           `json:"saturated"`
	Signals       [signalCount]signalDiagnostic `json:"signals"`
}

func measureRanking(candidates []rankCandidate, selected []int, funnel candidateFunnel, trained bool, policy *selectionPolicy) rankDiagnostics {
	d := rankDiagnostics{Funnel: funnel, Trained: trained, Picks: len(selected)}
	if len(selected) == 0 {
		return d
	}
	if policy != nil {
		d.Requested = int(math.Round(policy.budget * float64(d.Picks)))
	}
	sources := map[int64]bool{}
	for _, index := range selected {
		c := &candidates[index]
		sources[c.post.FeedID] = true
		if policy != nil && c.post.Strategy != strategies[familiar] {
			d.Exploration++
		}
		if math.Abs(*c.post.ContentScore) >= 0.95 {
			d.Saturated++
		}
		for i, contribution := range c.signals {
			if contribution != 0 {
				d.Signals[i].Active++
			}
			d.Signals[i].Mean += contribution / float64(d.Picks)
		}
	}
	d.Sources = len(sources)
	selectWithout := selectRanked
	if policy != nil {
		selectWithout = policy.selectList
	}
	for signal := range d.Signals {
		n := min(d.Picks, 10)
		other := selectWithout(candidates, n, signal)
		for pos := range selected[:n] {
			if pos >= len(other) || other[pos] != selected[pos] {
				d.Signals[signal].Changed++
			}
		}
	}
	return d
}
