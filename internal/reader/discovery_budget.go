package reader

import (
	"strings"
	"time"
)

// Reserve the day's distinct stories when generating the list, not per page
// load. Re-check eligibility against the current pool scope on every rebuild.
// A dismissal removes a story but does not refund its slot.
func (d *DB) dailyDiscovery(now time.Time, input *rankingInput, feeds []Feed, pool, picks []Post) ([]Post, error) {
	budget := max(0, min(5, input.cfg.DiscoveryPerDay))
	if budget == 0 || len(feeds) == 0 {
		return []Post{}, nil
	}
	day := now.UTC().Format(time.DateOnly)
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Acquire the SQLite writer before reading the allocation, including when
	// two devices request the first list simultaneously.
	if _, err = tx.Exec(`DELETE FROM daily_pool WHERE day<?`, day); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT post FROM daily_pool WHERE day=?`, day)
	if err != nil {
		return nil, err
	}
	assigned := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		assigned[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	urls, titles := map[string]bool{}, map[string]bool{}
	for _, p := range picks {
		urls[storyURL(p.URL)] = true
		titles[strings.ToLower(strings.TrimSpace(p.Title))] = true
	}
	var eligible []Post
	for _, p := range pool {
		u := storyURL(p.URL)
		if u == "" || urls[u] || titles[strings.ToLower(strings.TrimSpace(p.Title))] {
			continue
		}
		if len(assigned) >= budget && !assigned[p.ID] {
			continue
		}
		eligible = append(eligible, p)
	}
	list := BuildDiscoveryPicks(input.feeds, feeds, eligible, nil, input.classifier, budget, input.cfg.InterestTopics, input.feedback)
	out := []Post{}
	for _, p := range list {
		u, title := storyURL(p.URL), strings.ToLower(strings.TrimSpace(p.Title))
		if urls[u] || titles[title] {
			continue
		}
		if !assigned[p.ID] {
			if len(assigned) >= budget {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO daily_pool(day,post) VALUES(?,?)`, day, p.ID); err != nil {
				return nil, err
			}
			assigned[p.ID] = true
		}
		urls[u], titles[title] = true, true
		out = append(out, p)
	}
	return out, tx.Commit()
}

// Preserve the two API collections for existing readers. The PWA merges them
// by the returned positions; never use a pool ID in the personal offline bundle.
func interleaveDiscovery(picks, pool []Post) []Post {
	combined := make([]Post, 0, len(picks)+len(pool))
	for i, p := range picks {
		combined = append(combined, p)
		if len(pool) > 0 && i%5 == 2 {
			combined = append(combined, pool[0])
			pool = pool[1:]
		}
	}
	return append(combined, pool...)
}
