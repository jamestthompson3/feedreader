package reader

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// An explicit vote takes precedence over a bookmark, which takes precedence
// over observed reading. A one-screen article is not a completion on open.
func satisfaction(p Post) float64 {
	if p.ReadProgress < .2 || p.ReadSeconds < 5 {
		return 0
	}
	expected := math.Max(20, float64(p.WordCount)/4)
	if p.AudioURL != "" {
		expected = math.Max(60, float64(p.AudioDuration))
	}
	depth := clamp01(p.ReadProgress)
	return depth * clamp01(p.ReadSeconds/(expected*depth*.45))
}

func preference(p Post, blend float64) (weight float64, explicit bool) {
	switch {
	case p.Rating < 0 || p.State == PostDismissed:
		return -1.5, true
	case p.Rating > 0:
		return 2, true
	case p.SavedAt != nil:
		return 1.6, true
	case p.State == PostInProgress || p.State == PostRead:
		return blend * satisfaction(p), false
	}
	return 0, false
}

var profileWord = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}'-]+`)

func words(text string) []string {
	var out []string
	for _, word := range profileWord.FindAllString(strings.ToLower(text), -1) {
		if !stopwords[word] {
			out = append(out, word)
		}
	}
	return out
}

// Bounded title/tag and snippet features. Repetition within a story should
// not make a single click look like many independent endorsements.
func features(p Post) map[string]float64 {
	out := map[string]float64{}
	add := func(text string, weight float64) {
		w := words(text)
		for i, term := range w[:min(len(w), 80)] {
			out[term] = weight
			if i > 0 {
				out[w[i-1]+" "+term] = weight * 1.25
			}
		}
	}
	add(p.Summary, .32)
	add(p.Title, 1)
	for _, tag := range p.Tags {
		add(tag, 1)
	}
	return out
}

type horizons struct{ long, recent, session float64 }

func (h horizons) scaled(f float64) horizons {
	return horizons{h.long * f, h.recent * f, h.session * f}
}

func (h horizons) plus(b horizons) horizons {
	return horizons{h.long + b.long, h.recent + b.recent, h.session + b.session}
}

func (h horizons) value() float64 { return h.long + h.recent + h.session }

func historyWeight(p Post, now time.Time, session bool) horizons {
	stamp := p.votedAt
	for _, ts := range []*string{p.SavedAt, p.DismissedAt, p.OpenedAt} {
		if ts != nil && *ts > stamp {
			stamp = *ts
		}
	}
	age := ageDays(stamp, now)
	h := horizons{long: .55 * math.Exp2(-age/180), recent: .3 * math.Exp2(-age/10)}
	if session && age < 2.0/24 {
		h.session = .15 * math.Exp2(-age*24)
	}
	return h
}

type tasteProfile struct {
	terms              map[string]horizons
	ratings, reading   map[int64]float64
	authors, formats   map[string]float64
	positive, negative int
	semantic           semanticIndex
}

func formatKey(p Post) string {
	switch {
	case p.AudioURL != "":
		return "audio"
	case p.WordCount <= 0:
		return ""
	case p.WordCount < 500:
		return "short"
	case p.WordCount < 1600:
		return "medium"
	default:
		return "long"
	}
}

func authorKey(p Post) string { return strings.ToLower(strings.TrimSpace(p.Author)) }

func (c *ContentClassifier) Fit(posts []Post, blend float64, interests string) *ContentClassifier {
	return c.fitProfile(posts, AlgorithmConfig{EngagementSlider: blend, InterestTopics: interests}, time.Now().UTC())
}

func (c *ContentClassifier) fitProfile(posts []Post, cfg AlgorithmConfig, now time.Time) *ContentClassifier {
	m := &tasteProfile{terms: map[string]horizons{}, ratings: map[int64]float64{}, reading: map[int64]float64{}, authors: map[string]float64{}, formats: map[string]float64{}}
	for _, p := range posts {
		weight, explicit := preference(p, clamp01(cfg.EngagementSlider))
		if weight == 0 {
			continue
		}
		if weight > 0 {
			m.positive++
		} else {
			m.negative++
		}
		h := historyWeight(p, now, !cfg.NoSession).scaled(weight)
		for term, strength := range features(p) {
			m.terms[term] = m.terms[term].plus(h.scaled(strength))
		}
		// A dismissed topic is not a vote against the whole publication.
		if explicit && p.State != PostDismissed {
			m.ratings[p.FeedID] += h.value()
		} else if !explicit {
			m.reading[p.FeedID] += h.value()
		}
		if a := authorKey(p); a != "" {
			m.authors[a] += h.value()
		}
		if k := formatKey(p); k != "" {
			m.formats[k] += h.value()
		}
	}
	for _, phrase := range ParseInterestTopics(cfg.InterestTopics) {
		for term, strength := range features(Post{Title: phrase}) {
			m.terms[term] = m.terms[term].plus(horizons{long: 3 * strength})
		}
	}
	if cfg.Semantics {
		m.semantic = buildSemanticIndex(posts, m.terms)
	}
	c.profile = m
	return c
}

// Local distributional embeddings: represent a term by the other title words
// it occurs beside. Project the profile onto those same context dimensions.
// This uses no remote model, tokens, network requests or persistent vectors.
type semanticIndex struct {
	vectors  map[string]map[string]float64
	interest map[string]float64
}

func buildSemanticIndex(posts []Post, terms map[string]horizons) semanticIndex {
	index := semanticIndex{map[string]map[string]float64{}, map[string]float64{}}
	for _, p := range posts {
		w := words(p.Title + " " + strings.Join(p.Tags, " "))
		w = w[:min(16, len(w))]
		for _, a := range w {
			if index.vectors[a] == nil {
				index.vectors[a] = map[string]float64{}
			}
			for _, b := range w {
				if a != b {
					index.vectors[a][b]++
				}
			}
		}
	}
	for term, v := range index.vectors {
		normalize(v)
		for dim, x := range v {
			index.interest[dim] += x * terms[term].value()
		}
	}
	normalize(index.interest)
	return index
}

func normalize(v map[string]float64) {
	var norm float64
	for _, x := range v {
		norm += x * x
	}
	if norm == 0 {
		return
	}
	for k := range v {
		v[k] /= math.Sqrt(norm)
	}
}

func (s semanticIndex) similarity(p Post) float64 {
	if len(s.interest) == 0 {
		return 0
	}
	var best float64
	for _, word := range words(p.Title) {
		var dot float64
		for dim, v := range s.vectors[word] {
			dot += v * s.interest[dim]
		}
		if math.Abs(dot) > math.Abs(best) {
			best = dot
		}
	}
	return best
}

type tastePrediction struct {
	ContentPrediction
	parts    horizons
	semantic float64
}

func (m *tasteProfile) predict(p Post) tastePrediction {
	var h horizons
	var matching []scoredTerm
	for term, w := range features(p) {
		v, ok := m.terms[term]
		if !ok {
			continue
		}
		h = h.plus(v.scaled(w))
		matching = append(matching, scoredTerm{v.value() * w, term})
	}
	semantic := m.semantic.similarity(p)
	// Correlated unigrams and phrases are evidence, not independent votes.
	h = h.scaled(1 / (2.5 * math.Sqrt(float64(max(1, len(matching))))))
	if x := h.value(); x != 0 {
		h = h.scaled(math.Tanh(x) / x)
	}
	pos, neg := strongest(matching, 3)
	return tastePrediction{ContentPrediction{math.Tanh(h.value() + .3*semantic), pos, neg}, h, semantic}
}

func strongest(terms []scoredTerm, limit int) ([]string, []string) {
	sort.Slice(terms, func(i, j int) bool {
		a, b := math.Abs(terms[i].score), math.Abs(terms[j].score)
		if a == b {
			return terms[i].term < terms[j].term
		}
		return a > b
	})
	var pos, neg []string
	for _, t := range terms {
		if t.score > .01 {
			pos = append(pos, t.term)
		}
		if t.score < -.01 {
			neg = append(neg, t.term)
		}
	}
	return dedupeTerms(pos, limit), dedupeTerms(neg, limit)
}

func (m *tasteProfile) top(limit int) LearnedTopics {
	var terms []scoredTerm
	for k, v := range m.terms {
		terms = append(terms, scoredTerm{v.value(), k})
	}
	pos, neg := strongest(terms, limit)
	return LearnedTopics{len(terms) > 0, m.positive, m.negative, pos, neg}
}
