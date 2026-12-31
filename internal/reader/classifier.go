package reader

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

var tokenRe = regexp.MustCompile(`[a-z][a-z0-9'-]{2,}`)

var stopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "this": true, "that": true,
	"your": true, "about": true, "into": true, "have": true, "will": true, "what": true, "when": true,
	"where": true, "which": true, "their": true, "there": true, "been": true, "more": true, "some": true,
	"than": true, "then": true, "them": true, "they": true, "were": true, "just": true, "over": true,
	"also": true, "how": true, "why": true, "who": true, "are": true, "was": true, "not": true,
	"but": true, "can": true, "all": true, "new": true, "out": true, "one": true, "two": true,
	"you": true, "our": true, "his": true, "her": true, "its": true, "has": true, "had": true,
	"did": true, "does": true, "would": true, "could": true, "should": true, "may": true, "might": true,
	"much": true, "many": true, "very": true, "most": true, "other": true, "such": true, "only": true,
	"own": true, "same": true, "too": true, "here": true, "after": true, "before": true, "between": true,
	"through": true, "during": true, "under": true, "again": true, "further": true, "once": true, "each": true,
	"few": true, "both": true, "any": true, "because": true, "while": true, "being": true, "having": true,
	"doing": true, "get": true, "got": true, "make": true, "made": true, "like": true, "know": true,
	"think": true, "see": true, "way": true, "well": true, "back": true, "even": true, "still": true,
	"first": true, "last": true, "long": true, "great": true, "little": true, "good": true, "time": true,
	"year": true, "years": true, "day": true, "days": true, "week": true, "month": true, "today": true,
	"now": true, "post": true, "blog": true, "article": true, "read": true, "reading": true, "write": true,
	"writing": true, "really": true, "actually": true, "going": true, "thing": true, "things": true,
	"something": true, "anything": true, "everything": true, "nothing": true, "people": true,
	"don't": true, "doesn't": true, "didn't": true, "won't": true, "can't": true, "isn't": true,
	"aren't": true, "it's": true, "that's": true, "there's": true, "you're": true, "we're": true,
	"they're": true, "i'm": true, "i've": true,
	"ago": true, "via": true, "per": true, "amp": true, "https": true, "http": true, "www": true,
	"com": true, "org": true, "net": true,
}

func tokenize(text string) []string {
	raw := tokenRe.FindAllString(strings.ToLower(text), -1)
	out := make([]string, 0, len(raw))
	for _, w := range raw {
		w = strings.Trim(w, "'-")
		if len(w) >= 3 && !stopwords[w] {
			out = append(out, w)
		}
	}
	return out
}

func ParseInterestTopics(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' })
	seen := map[string]bool{}
	var out []string
	for _, p := range parts {
		clean := strings.TrimSpace(p)
		if clean == "" {
			continue
		}
		k := strings.ToLower(clean)
		if !seen[k] {
			seen[k] = true
			out = append(out, clean)
		}
	}
	return out
}

func ExtractContentFeatures(post Post) map[string]float64 {
	feats := map[string]float64{}

	titleWords := tokenize(post.Title)
	for _, w := range titleWords {
		feats[w] += 3.0
	}
	for i := 0; i+1 < len(titleWords); i++ {
		feats[titleWords[i]+" "+titleWords[i+1]] += 3.5
	}

	for _, tag := range post.Tags {
		tw := tokenize(tag)
		for _, w := range tw {
			feats[w] += 3.0
		}
		if len(tw) == 2 {
			feats[tw[0]+" "+tw[1]] += 3.5
		}
	}

	summaryWords := tokenize(post.Summary)
	for _, w := range summaryWords {
		feats[w] += 1.0
	}
	for i := 0; i+1 < len(summaryWords); i++ {
		feats[summaryWords[i]+" "+summaryWords[i+1]] += 1.2
	}

	return feats
}

type ContentPrediction struct {
	Score         float64
	PositiveTerms []string
	NegativeTerms []string
}

type LearnedTopics struct {
	Trained      bool     `json:"trained"`
	PositiveDocs int      `json:"positive_docs"`
	NegativeDocs int      `json:"negative_docs"`
	Interested   []string `json:"interested"`
	Dismissed    []string `json:"dismissed"`
}

// ContentClassifier is a pure-Go TF-IDF weighted Multinomial Naive Bayes model
// over unigrams and bigrams. Feed identity is intentionally excluded so dismissing
// off-topic posts on a blog does not penalize other topics on that same blog.
type ContentClassifier struct {
	profile       *tasteProfile
	legacyHistory []Post
	alpha         float64
	idf           map[string]float64
	posCounts     map[string]float64
	negCounts     map[string]float64
	termLLR       map[string]float64
	posDocs       int
	negDocs       int
	vocabSize     int
}

func NewContentClassifier() *ContentClassifier {
	return &ContentClassifier{alpha: 1.0}
}

func (c *ContentClassifier) IsTrained() bool {
	if c.profile != nil {
		return len(c.profile.terms) > 0
	}
	return c.posDocs >= 2 && c.negDocs >= 2 && c.vocabSize > 0
}

// fitBaseline is retained for private shadow comparisons only.
func (c *ContentClassifier) fitBaseline(posts []Post, engagementSlider float64, interestTopics string) *ContentClassifier {
	c.legacyHistory = posts
	slider := clamp01(engagementSlider)
	docFreq := map[string]int{}
	extracted := make([]map[string]float64, len(posts))

	for i, p := range posts {
		feats := ExtractContentFeatures(p)
		extracted[i] = feats
		for term := range feats {
			docFreq[term]++
		}
	}

	nDocs := float64(max(1, len(posts)))
	c.idf = make(map[string]float64, len(docFreq))
	for term, df := range docFreq {
		c.idf[term] = math.Log((nDocs+1.0)/(float64(df)+1.0)) + 1.0
	}

	c.posCounts = map[string]float64{}
	c.negCounts = map[string]float64{}
	c.posDocs = 0
	c.negDocs = 0

	for i, p := range posts {
		feats := extracted[i]
		if len(feats) == 0 {
			continue
		}
		posW, negW := postTrainingWeights(p, slider)
		if posW > 0 {
			c.posDocs++
			for term, tf := range feats {
				c.posCounts[term] += posW * math.Log1p(tf) * c.idf[term]
			}
		}
		if negW > 0 {
			c.negDocs++
			for term, tf := range feats {
				c.negCounts[term] += negW * math.Log1p(tf) * c.idf[term]
			}
		}
	}

	// Inject user-defined Scour-style interest phrases as strong positive priors
	for _, phrase := range ParseInterestTopics(interestTopics) {
		words := tokenize(phrase)
		if len(words) == 0 {
			continue
		}
		c.posDocs++
		for _, w := range words {
			idfVal := c.idf[w]
			if idfVal == 0 {
				idfVal = 2.2
			}
			c.posCounts[w] += 3.5 * idfVal
		}
		for i := 0; i+1 < len(words); i++ {
			bg := words[i] + " " + words[i+1]
			idfVal := c.idf[bg]
			if idfVal == 0 {
				idfVal = 3.0
			}
			c.posCounts[bg] += 5.0 * idfVal
		}
	}

	vocab := map[string]struct{}{}
	posTotal, negTotal := 0.0, 0.0
	for t, v := range c.posCounts {
		vocab[t] = struct{}{}
		posTotal += v
	}
	for t, v := range c.negCounts {
		vocab[t] = struct{}{}
		negTotal += v
	}

	c.vocabSize = len(vocab)
	c.termLLR = make(map[string]float64, c.vocabSize)
	if c.vocabSize > 0 {
		denomPos := posTotal + c.alpha*float64(c.vocabSize)
		denomNeg := negTotal + c.alpha*float64(c.vocabSize)
		for term := range vocab {
			pPos := (c.posCounts[term] + c.alpha) / denomPos
			pNeg := (c.negCounts[term] + c.alpha) / denomNeg
			c.termLLR[term] = math.Log(pPos / pNeg)
		}
	}
	return c
}

type scoredTerm struct {
	score float64
	term  string
}

func (c *ContentClassifier) Predict(post Post) ContentPrediction {
	if c.profile != nil {
		return c.profile.predict(post).ContentPrediction
	}
	if !c.IsTrained() {
		return ContentPrediction{}
	}
	feats := ExtractContentFeatures(post)
	if len(feats) == 0 {
		return ContentPrediction{}
	}

	var contribs []scoredTerm
	totalWeight, weightedLLR := 0.0, 0.0
	for term, tf := range feats {
		llr, ok := c.termLLR[term]
		if !ok {
			continue
		}
		idf := c.idf[term]
		if idf == 0 {
			idf = 1.0
		}
		w := math.Log1p(tf) * idf
		contrib := w * llr
		weightedLLR += contrib
		totalWeight += w
		if math.Abs(llr) >= 0.25 {
			contribs = append(contribs, scoredTerm{score: contrib, term: term})
		}
	}
	if totalWeight <= 0 {
		return ContentPrediction{}
	}

	norm := weightedLLR / math.Sqrt(totalWeight+2.0)
	score := math.Tanh(norm * 0.65)

	sort.Slice(contribs, func(i, j int) bool { return contribs[i].score > contribs[j].score })
	var posRaw, negRaw []string
	for _, st := range contribs {
		if st.score > 0.15 {
			posRaw = append(posRaw, st.term)
		}
	}
	for i := len(contribs) - 1; i >= 0; i-- {
		if contribs[i].score < -0.15 {
			negRaw = append(negRaw, contribs[i].term)
		}
	}
	return ContentPrediction{
		Score:         score,
		PositiveTerms: dedupeTerms(posRaw, 3),
		NegativeTerms: dedupeTerms(negRaw, 3),
	}
}

func (c *ContentClassifier) TopLearnedTopics(limit int) LearnedTopics {
	if c.profile != nil {
		return c.profile.top(limit)
	}
	if !c.IsTrained() {
		return LearnedTopics{
			Trained:      false,
			PositiveDocs: c.posDocs,
			NegativeDocs: c.negDocs,
			Interested:   []string{},
			Dismissed:    []string{},
		}
	}
	var pos, neg []scoredTerm
	for term, llr := range c.termLLR {
		if llr > 0.25 && c.posCounts[term] > 0 {
			pos = append(pos, scoredTerm{score: llr * math.Log1p(c.posCounts[term]), term: term})
		} else if llr < -0.25 && c.negCounts[term] > 0 {
			neg = append(neg, scoredTerm{score: -llr * math.Log1p(c.negCounts[term]), term: term})
		}
	}
	sort.Slice(pos, func(i, j int) bool { return pos[i].score > pos[j].score })
	sort.Slice(neg, func(i, j int) bool { return neg[i].score > neg[j].score })

	posTerms := make([]string, len(pos))
	for i, s := range pos {
		posTerms[i] = s.term
	}
	negTerms := make([]string, len(neg))
	for i, s := range neg {
		negTerms[i] = s.term
	}
	return LearnedTopics{
		Trained:      true,
		PositiveDocs: c.posDocs,
		NegativeDocs: c.negDocs,
		Interested:   dedupeTerms(posTerms, limit),
		Dismissed:    dedupeTerms(negTerms, limit),
	}
}

func postTrainingWeights(p Post, slider float64) (posW, negW float64) {
	dismissed := p.State == PostDismissed
	saved := p.SavedAt != nil && *p.SavedAt != ""
	opened := p.State == PostInProgress || p.State == PostRead

	expPos, expNeg := 0.0, 0.0
	if p.Rating == 1 || saved {
		expPos = 2.0
	}
	if dismissed || p.Rating == -1 {
		expNeg = 2.0
	}

	impPos, impNeg := 0.0, 0.0
	if saved {
		impPos = 1.5
	} else if opened && !dismissed && p.Rating >= 0 {
		impPos = 0.6 + 0.9*p.ReadProgress
	}
	if dismissed {
		impNeg = 2.0
	}

	posW = (1.0-slider)*expPos + slider*impPos
	negW = (1.0-slider)*expNeg + slider*impNeg

	if p.Rating == 1 || saved {
		posW = math.Max(posW, 0.8)
	}
	if dismissed || p.Rating == -1 {
		negW = math.Max(negW, 1.0)
	}
	return posW, negW
}

func dedupeTerms(terms []string, limit int) []string {
	out := []string{}
	for _, term := range terms {
		dup := false
		for _, ex := range out {
			if strings.Contains(term, ex) || strings.Contains(ex, term) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, term)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
