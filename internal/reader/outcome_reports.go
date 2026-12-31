package reader

import (
	"database/sql"
	"math"
)

// Fixed schema for personal-2. Do not expose arbitrary dimensions or joins.
var outcomeLabels = [...]string{"Familiar", "Adjacent", "Overlooked", "Wild card", "Discovery", "Positions 1–3", "Positions 4–10", "Positions 11+", "Trial: fixed", "Trial: adaptive",
	"Led by freshness", "Led by topic", "Led by feed ratings", "Led by feed reading", "Led by exploration", "Led by subscription level", "Led by author", "Led by format", "Led by recent interests", "Led by session", "Led by related concepts"}

type outcomeCell struct {
	accounts, views                                             int
	positive, squares, meaningful, saved, dismissed, subscribed float64
}

type outcomeRate struct {
	Label      string  `json:"label"`
	Accounts   int     `json:"accounts_at_least"`
	Views      int     `json:"views_at_least"`
	Meaningful float64 `json:"meaningful"`
	Positive   float64 `json:"positive"`
	Margin     float64 `json:"margin"`
	Saved      float64 `json:"saved"`
	Dismissed  float64 `json:"dismissed"`
	Subscribed float64 `json:"subscribed"`
}

func (c *outcomeCell) add(views, positive, meaningful, saved, dismissed, subscribed int) {
	if views < 1 || views > 140 {
		return
	}
	n := float64(views)
	good := float64(positive) / n
	c.accounts++
	c.views += views
	c.positive += good
	c.meaningful += float64(meaningful) / n
	c.squares += good * good
	c.saved += float64(saved) / n
	c.dismissed += float64(dismissed) / n
	c.subscribed += float64(subscribed) / n
}

func (c outcomeCell) rate(label string) outcomeRate {
	n := float64(c.accounts)
	percent := func(sum float64) float64 { return 5 * math.Round(20*sum/n) }
	// Descriptive normal approximation across account means, not independent
	// impressions. Round the uncertainty outwards and include rounding error.
	variance := max(0, (c.squares-c.positive*c.positive/n)/(n-1))
	margin := 5 * math.Ceil((196*math.Sqrt(variance/n)+2.5)/5)
	return outcomeRate{label, c.accounts / 20 * 20, c.views / 100 * 100, percent(c.meaningful), percent(c.positive), margin, percent(c.saved), percent(c.dismissed), percent(c.subscribed)}
}

func collectOutcomes(db *sql.DB, pending map[string]*rankTotals) error {
	rows, err := db.Query(`SELECT week,cell,views,positive,meaningful,saved,dismissed,subscribed FROM outcome_samples
	 WHERE version=? AND EXISTS(SELECT 1 FROM settings WHERE key='share_outcomes' AND value='true')`, rankingVersion)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var week string
		var cell, views, positive, meaningful, saved, dismissed, subscribed int
		if err := rows.Scan(&week, &cell, &views, &positive, &meaningful, &saved, &dismissed, &subscribed); err != nil {
			return err
		}
		if t := pending[week]; t != nil && cell >= 0 && cell < len(outcomeLabels) {
			t.cells[cell].add(views, positive, meaningful, saved, dismissed, subscribed)
		}
	}
	return rows.Err()
}

func (t *rankTotals) weeklyRelease() *rankRates {
	r := t.release()
	for i, c := range t.cells {
		if c.accounts < minAccounts || c.views < minPicks {
			continue
		}
		if r == nil {
			r = &rankRates{OutcomesOnly: true}
		}
		r.Outcomes = append(r.Outcomes, c.rate(outcomeLabels[i]))
	}
	return r
}
