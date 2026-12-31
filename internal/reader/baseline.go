package reader

import "math"

// The legacy scorer is diagnostic-only. It sees sanitized training history,
// while shared eligibility and source limits use the unmodified library.
type baselineScorer struct {
	classifier         *ContentClassifier
	explicit, implicit map[int64][]float64
}

func newBaselineScorer(classifier *ContentClassifier) *baselineScorer {
	if classifier.profile != nil {
		return nil
	}
	feedExp := map[int64][]float64{}
	feedImp := map[int64][]float64{}

	for _, p := range classifier.legacyHistory {
		if p.Rating == 1 {
			feedExp[p.FeedID] = append(feedExp[p.FeedID], 1.0)
		} else if p.Rating == -1 && p.State != PostDismissed {
			feedExp[p.FeedID] = append(feedExp[p.FeedID], -0.35)
		}
		if p.State == PostInProgress || p.State == PostRead {

			imp := math.Min(1.0, 0.25+0.55*p.ReadProgress+0.20*math.Min(1.0, p.ReadSeconds/120.0))
			feedImp[p.FeedID] = append(feedImp[p.FeedID], imp)
		}
	}
	return &baselineScorer{classifier, feedExp, feedImp}
}

func (b *baselineScorer) candidate(p Post, feed Feed, cfg AlgorithmConfig, age, rate float64, dayKey string, cap int) rankCandidate {
	classifier := b.classifier
	slider, recW := clamp01(cfg.EngagementSlider), clamp01(cfg.RecencyWeight)
	serend := min(.6, clamp01(cfg.Serendipity))
	expF := smoothedAvg(b.explicit[p.FeedID], 1.5)
	impF := smoothedAvg(b.implicit[p.FeedID], 2.0)
	pred := classifier.Predict(p)
	feedWeight := 1.0
	if classifier.IsTrained() {
		feedWeight = 0.25
	}

	recency := math.Exp(-age / 12.0)

	surpriseBoost := 0.0
	if serend > 0 && len(b.implicit[p.FeedID]) <= 1 && rate < 3.0 && pred.Score >= -0.05 {
		surpriseBoost = serend * (0.45 + 0.85*dailyJitter(p.ID, dayKey))
	}

	levelBoost := 0.0
	if feed.Level == LevelPinned {
		levelBoost = 0.35
	} else if feed.Level == LevelQuiet {
		levelBoost = -0.25
	}

	signals := rankSignals{
		freshness: recW * 0.9 * recency,
		topic:     1.35 * (1 - feedWeight) * pred.Score,
		ratings:   1.35 * feedWeight * (1 - slider) * expF,
		reading:   1.35 * feedWeight * slider * impF,
		surprise:  surpriseBoost,
		priority:  levelBoost,
	}
	score := signals.total()
	sc := math.Round(pred.Score*1000) / 1000
	p.PickScore = math.Round(score*1000) / 1000
	p.PickReason = explainPick(expF, impF, pred.Score, pred.PositiveTerms, feed.Level, age, slider, surpriseBoost >= 0.22 && pred.Score < 0.25)
	p.ContentScore = &sc
	p.PositiveTerms = pred.PositiveTerms
	p.NegativeTerms = pred.NegativeTerms
	return rankCandidate{post: p, signals: signals, cap: cap}
}
