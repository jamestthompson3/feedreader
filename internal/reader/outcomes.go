package reader

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

// Tickets live only in this account's memory. A client cannot choose an arm,
// position, strategy, date or article ID, or submit free-form analytics fields.
type rankTicket struct {
	day                      string
	pool                     bool
	post                     int64
	strategy, bucket, driver int
	arm                      string
	shared                   bool
}

func (sp *UserSpace) prepareSlate(picks, pool []Post, settings map[string]string, now time.Time) {
	sp.cacheMu.Lock()
	defer sp.cacheMu.Unlock()
	if sp.tickets == nil || len(sp.tickets) > 200 {
		sp.tickets = map[string]rankTicket{}
	}
	shared := settings["share_outcomes"] == "true"
	remember := settings["learn_exposure"] == "true" && settings["learn_reading"] == "true" && parseFloatSetting(settings, "engagement_slider", .55) > 0
	personal, external := 0, 0
	for pos, p := range interleaveDiscovery(picks, pool) {
		var target *Post
		if p.IsDiscovery {
			target = &pool[external]
			external++
		} else {
			target = &picks[personal]
			personal++
		}
		target.Position = pos + 1
		if !remember && !shared {
			continue
		}
		bucket := 0
		if pos >= 3 {
			bucket = 1
		}
		if pos >= 10 {
			bucket = 2
		}
		target.Ticket = rand.Text()
		sp.tickets[target.Ticket] = rankTicket{now.UTC().Format(time.DateOnly), p.IsDiscovery, p.ID, slices.Index(strategies[:], p.Strategy), bucket, p.driver, settings["experiment"], shared}
	}
}

// Updates are idempotent flags on an observed recommendation. We never record
// an open, dwell time, scroll position, or a list that wasn't on screen here.
var outcomeActions = map[string]string{
	"read": "success=1", "save": "saved=1", "unsave": "saved=0",
	"dismiss": "dismissed=1", "restore": "dismissed=0", "subscribe": "subscribed=1",
	"like": "liked=1,dismissed=0", "dislike": "liked=0,dismissed=1", "neutral": "liked=0,dismissed=0",
}

func (s *Server) handleOutcome(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	var event struct {
		Ticket string `json:"ticket"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&event); err != nil {
		writeErr(w, 400, "Invalid event")
		return
	}
	sp.cacheMu.RLock()
	t, ok := sp.tickets[event.Ticket]
	sp.cacheMu.RUnlock()
	now := time.Now().UTC()
	if ok && t.day == now.Format(time.DateOnly) {
		if err := sp.DB.recordOutcome(t, event.Action, now); err != nil {
			writeErr(w, 500, "Could not update counters")
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (d *DB) recordOutcome(t rankTicket, action string, now time.Time) error {
	update, known := outcomeActions[action]
	if !known && action != "visible" {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sharing, local bool
	var arm string
	err = tx.QueryRow(`SELECT (SELECT value FROM settings WHERE key='share_outcomes')='true',
		(SELECT count(*) FROM settings WHERE key IN ('learn_exposure','learn_reading') AND value='true')=2,
		(SELECT value FROM settings WHERE key='experiment')`).Scan(&sharing, &local, &arm)
	if err != nil || (!sharing && !local) || sharing != t.shared || arm != t.arm {
		return err
	}
	var result sql.Result
	if action == "visible" {
		result, err = tx.Exec(`INSERT OR IGNORE INTO rank_views(day,pool,post,strategy,bucket,driver,arm,shared)
		 SELECT ?,?,?,?,?,?,?,? WHERE (SELECT count(*) FROM rank_views WHERE day=?)<20`, t.day, t.pool, t.post, t.strategy, t.bucket, t.driver, t.arm, sharing, t.day)
	} else {
		// Only the literal assignments in outcomeActions can reach this query.
		result, err = tx.Exec(`UPDATE rank_views SET `+update+` WHERE day=? AND pool=? AND post=?`, t.day, t.pool, t.post)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if sharing {
		if err := summarizeWeek(tx, rankWeek(now).Format(time.DateOnly)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Fixed marginals, never cross-tabs. A participant contributes up to twenty
// distinct rendered items per day. Only these bounded counts survive day 14.
func summarizeWeek(tx *sql.Tx, week string) error {
	_, err := tx.Exec(`WITH seen AS (
	 SELECT strategy,bucket,arm,driver,success,(success OR saved OR liked OR subscribed) AND NOT dismissed AS good,saved,dismissed,subscribed
	 FROM rank_views WHERE shared=1 AND day>=? AND day<date(?, '+7 days')
	), cells AS (
	 SELECT strategy AS cell,good,success,saved,dismissed,subscribed FROM seen UNION ALL
	 SELECT 5+bucket,good,success,saved,dismissed,subscribed FROM seen UNION ALL
	 SELECT 9+driver,good,success,saved,dismissed,subscribed FROM seen WHERE driver>0 UNION ALL
	 SELECT CASE arm WHEN 'fixed' THEN 8 ELSE 9 END,good,success,saved,dismissed,subscribed FROM seen WHERE arm IN ('adaptive','fixed')
	)
	INSERT OR REPLACE INTO outcome_samples(week,version,cell,views,positive,meaningful,saved,dismissed,subscribed)
	SELECT ?,?,cell,count(*),sum(good),sum(success),sum(saved),sum(dismissed),sum(subscribed) FROM cells GROUP BY cell`, week, week, week, rankingVersion)
	return err
}

func (d *DB) pruneLearning(now time.Time) error {
	if _, err := d.sql.Exec(`DELETE FROM rank_views WHERE day<?`, retentionDay(now)); err != nil {
		return err
	}
	if _, err := d.sql.Exec(`DELETE FROM daily_pool WHERE day<?`, now.UTC().Format(time.DateOnly)); err != nil {
		return err
	}
	cutoff := rankWeek(now).AddDate(0, 0, -7*reportWeeks).Format(time.DateOnly)
	if _, err := d.sql.Exec(`DELETE FROM outcome_samples WHERE week<?`, cutoff); err != nil {
		return err
	}
	_, err := d.sql.Exec(`DELETE FROM rank_samples WHERE week<?`, cutoff)
	return err
}
