package reader

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// Keep only the latest feedback and accumulated eligible seconds, not an
// interaction timeline. Install after legacy post migrations. Reset clears
// these marks without touching read state, bookmarks or explicit filters.
const learningSchema = `
CREATE TABLE IF NOT EXISTS learning_marks (
 post INTEGER PRIMARY KEY REFERENCES posts(id) ON DELETE CASCADE,
 voted TEXT NOT NULL DEFAULT '', bookmarked INTEGER NOT NULL DEFAULT 0,
 seconds REAL NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS learned_vote AFTER UPDATE OF rating,dismissed_at ON posts
WHEN old.rating != new.rating OR old.dismissed_at IS NOT new.dismissed_at BEGIN
 INSERT INTO learning_marks(post,voted) VALUES(new.id,strftime('%Y-%m-%dT%H:%M:%SZ','now'))
 ON CONFLICT(post) DO UPDATE SET voted=excluded.voted;
END;
CREATE TRIGGER IF NOT EXISTS learned_save AFTER UPDATE OF saved_at ON posts
WHEN old.saved_at IS NOT new.saved_at BEGIN
 INSERT INTO learning_marks(post,bookmarked) VALUES(new.id,new.saved_at IS NOT NULL)
 ON CONFLICT(post) DO UPDATE SET bookmarked=excluded.bookmarked;
END;
CREATE TRIGGER IF NOT EXISTS learned_seconds AFTER UPDATE OF read_seconds ON posts
WHEN new.read_seconds > old.read_seconds AND (SELECT value FROM settings WHERE key='learn_reading')='true'
 AND EXISTS(SELECT 1 FROM settings WHERE key='reading_boundary') BEGIN
 INSERT INTO learning_marks(post,seconds) VALUES(new.id,new.read_seconds-old.read_seconds)
 ON CONFLICT(post) DO UPDATE SET seconds=seconds+excluded.seconds;
END;
CREATE TABLE IF NOT EXISTS daily_pool(day TEXT, post INTEGER, PRIMARY KEY(day,post));
CREATE TABLE IF NOT EXISTS rank_views (
 day TEXT, pool INTEGER, post INTEGER, strategy INTEGER, bucket INTEGER, driver INTEGER,
 arm TEXT, shared INTEGER, success INTEGER DEFAULT 0, saved INTEGER DEFAULT 0,
 dismissed INTEGER DEFAULT 0, liked INTEGER DEFAULT 0, subscribed INTEGER DEFAULT 0, PRIMARY KEY(day,pool,post)
);
CREATE TABLE IF NOT EXISTS outcome_samples (
 week TEXT, version TEXT, cell INTEGER, views INTEGER, positive INTEGER, meaningful INTEGER, saved INTEGER, dismissed INTEGER, subscribed INTEGER,
 PRIMARY KEY(week,version,cell)
);
`

type learningMark struct {
	vote    string
	saved   bool
	seconds float64
}

func (d *DB) trainingHistory(posts []Post, settings map[string]string) ([]Post, error) {
	rows, err := d.sql.Query(`SELECT post,voted,bookmarked,seconds FROM learning_marks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marks := map[int64]learningMark{}
	for rows.Next() {
		var id int64
		var m learningMark
		if err := rows.Scan(&id, &m.vote, &m.saved, &m.seconds); err != nil {
			return nil, err
		}
		marks[id] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Post, 0, len(posts))
	implicit := settings["learn_reading"] == "true" && parseFloatSetting(settings, "engagement_slider", .55) > 0
	for _, p := range posts {
		m := marks[p.ID]
		p.votedAt = m.vote
		if settings["profile_reset"] != "" {
			if !m.saved {
				p.SavedAt = nil
			}
			if m.vote == "" {
				p.Rating, p.DismissedAt = 0, nil
				if p.State == PostDismissed {
					p.State = PostUnread
				}
			}
		}
		if settings["reading_boundary"] != "" {
			p.ReadSeconds = m.seconds
		}
		if !implicit || p.ReadSeconds == 0 {
			p.OpenedAt, p.ReadSeconds, p.ReadProgress = nil, 0, 0
			if p.State != PostDismissed {
				p.State = PostUnread
			}
		}
		out = append(out, p)
	}
	return out, nil
}

type learningOptions struct {
	Reading    *bool `json:"reading"`
	Session    *bool `json:"session"`
	Exposure   *bool `json:"exposure"`
	Semantic   *bool `json:"semantic"`
	Outcomes   *bool `json:"outcomes"`
	Experiment *bool `json:"experiment"`
	Reset      bool  `json:"reset"`
}

func putOption(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)`, key, value)
	return err
}

func (d *DB) changeLearning(o learningOptions) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, p := range map[string]*bool{"learn_reading": o.Reading, "learn_session": o.Session, "learn_exposure": o.Exposure, "local_semantics": o.Semantic, "share_outcomes": o.Outcomes} {
		if p != nil {
			if err := putOption(tx, k, strconv.FormatBool(*p)); err != nil {
				return err
			}
		}
	}
	if o.Reset {
		if err := putOption(tx, "profile_reset", UTCNowISO()); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM learning_marks`); err != nil {
			return err
		}
	}
	stopReading := o.Reading != nil && !*o.Reading
	if o.Reset || stopReading {
		if err := putOption(tx, "reading_boundary", "true"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE learning_marks SET seconds=0`); err != nil {
			return err
		}
	}
	if o.Reset || stopReading || o.Exposure != nil || o.Outcomes != nil || o.Experiment != nil {
		if _, err := tx.Exec(`DELETE FROM outcome_samples WHERE week=?`, rankWeek(time.Now()).Format(time.DateOnly)); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM rank_views`); err != nil {
			return err
		}
	}
	if o.Outcomes != nil && !*o.Outcomes {
		if _, err := tx.Exec(`DELETE FROM outcome_samples`); err != nil {
			return err
		}
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT count(*)=3 FROM settings WHERE key IN ('learn_reading','learn_exposure','share_outcomes') AND value='true'`).Scan(&eligible); err != nil {
		return err
	}
	if !eligible || o.Experiment != nil {
		if _, err := tx.Exec(`DELETE FROM outcome_samples WHERE cell IN (8,9)`); err != nil {
			return err
		}
		arm := "off"
		if eligible && o.Experiment != nil && *o.Experiment {
			// Stable across requests and devices; no user identifier in assignment.
			var b [1]byte
			if _, err := rand.Read(b[:]); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO settings(key,value) VALUES('trial_assignment',?)`, []string{"fixed", "adaptive"}[b[0]%2]); err != nil {
				return err
			}
			if err := tx.QueryRow(`SELECT value FROM settings WHERE key='trial_assignment'`).Scan(&arm); err != nil {
				return err
			}
		}
		if err := putOption(tx, "experiment", arm); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) handleLearning(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	if r.Header.Get("Authorization") != "" {
		writeErr(w, 403, "Use a signed-in browser")
		return
	}
	var o learningOptions
	if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
		writeErr(w, 400, "Invalid settings")
		return
	}
	if err := sp.DB.changeLearning(o); err != nil {
		writeErr(w, 500, "Could not update learning")
		return
	}
	sp.cacheMu.Lock()
	sp.tickets = nil
	sp.cacheMu.Unlock()
	sp.InvalidateBootstrap()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func retentionDay(now time.Time) string { return now.UTC().AddDate(0, 0, -13).Format(time.DateOnly) }
