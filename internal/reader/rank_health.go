package reader

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	reportWeeks = 6
	minAccounts = 20
	minPicks    = 100
)

func rankWeek(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour)
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}

func (d *DB) setRankConsent(enabled bool) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES('share_rank_stats',?)`, strconv.FormatBool(enabled)); err != nil {
		return err
	}
	if !enabled {
		if _, err := tx.Exec(`DELETE FROM rank_samples`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func diagnose(sp *UserSpace) (rankDiagnostics, error) {
	var d rankDiagnostics
	input, err := loadRankingInput(sp)
	if err != nil {
		return d, err
	}
	current := rankChefsChoice(input.feeds, input.posts, input.rules, input.cfg, input.classifier, 20, &d)
	// Shadow only. The legacy scorer sees the same learning boundaries, filters
	// and eligible posts. Never display its results or count them as views.
	legacy := input.cfg
	legacy.Policy = nil
	model := NewContentClassifier().fitBaseline(input.training, legacy.EngagementSlider, legacy.InterestTopics)
	shadow := rankChefsChoice(input.feeds, input.posts, input.rules, legacy, model, 20, nil)
	sources := map[int64]bool{}
	for _, p := range shadow {
		sources[p.FeedID] = true
	}
	d.ShadowSources = len(sources)
	for i, p := range current[:min(len(current), 10)] {
		if i >= len(shadow) || shadow[i].ID != p.ID {
			d.ShadowChanged++
		}
	}
	return d, nil
}

// Preview is private, not an enrollment or a sample. POST avoids the PWA's GET cache.
func (s *Server) handleRankPreview(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	w.Header().Set("Cache-Control", "no-store")
	d, err := diagnose(sp)
	if err != nil {
		writeErr(w, 500, "Could not preview ranking")
		return
	}
	writeJSON(w, 200, map[string]any{"version": rankingVersion, "diagnostics": d})
}

// Only the client trigger crosses the wire. Recompute on the server instead of
// accepting arbitrary telemetry fields or mistaking cached picks for impressions.
func (s *Server) handleRankSample(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	if err := sampleRanking(sp, rankWeek(time.Now())); err != nil {
		writeErr(w, 500, "Could not sample ranking")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func sampleRanking(sp *UserSpace, week time.Time) error {
	key := week.Format(time.DateOnly)
	var needed bool
	err := sp.DB.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM settings WHERE key='share_rank_stats' AND value='true')
		AND NOT EXISTS(SELECT 1 FROM rank_samples WHERE week=?)`, key).Scan(&needed)
	if err != nil || !needed {
		return err
	}
	d, err := diagnose(sp)
	if err != nil || d.Picks == 0 {
		return err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	// Recheck consent atomically against a concurrent opt-out. One list per
	// account/week, even across retries, multiple devices or version changes.
	_, err = sp.DB.sql.Exec(`INSERT OR IGNORE INTO rank_samples(week,version,summary)
		SELECT ?,?,? FROM settings WHERE key='share_rank_stats' AND value='true'`, key, rankingVersion, string(raw))
	if err != nil {
		return err
	}
	_, err = sp.DB.sql.Exec(`DELETE FROM rank_samples WHERE week < ?`, week.AddDate(0, 0, -7*reportWeeks).Format(time.DateOnly))
	return err
}

// Each field is an account-weighted fraction, not a count of individual events.
// All fractions use the same population; there are no conditional subgroups.
type rankRates struct {
	OutcomesOnly bool          `json:"outcomes_only,omitempty"`
	Outcomes     []outcomeRate `json:"outcomes,omitempty"`
	Exploration  float64       `json:"exploration"`
	Requested    float64       `json:"requested"`
	Shadow       float64       `json:"shadow"`
	Trained      float64       `json:"trained"`
	Distinct     float64       `json:"distinct"`
	Saturated    float64       `json:"saturated"`
	Eligible     float64       `json:"eligible"`
	Active       rankSignals   `json:"active"`
	Changed      rankSignals   `json:"changed"`
}

type rankTotals struct {
	cells           [len(outcomeLabels)]outcomeCell
	accounts, picks int
	sum             rankRates
	baseline        *rankTotals
}

func (t *rankTotals) add(d rankDiagnostics) {
	if d.Picks < 1 || d.Picks > 20 {
		return
	}
	t.accounts++
	t.picks += d.Picks
	t.sum.Exploration += float64(d.Exploration) / float64(d.Picks)
	t.sum.Requested += float64(d.Requested) / float64(d.Picks)
	t.sum.Shadow += float64(d.ShadowChanged) / float64(min(10, d.Picks))
	if d.Trained {
		t.sum.Trained++
	}
	f := d.Funnel
	t.sum.Eligible += float64(f.Eligible) / float64(f.Hidden+f.History+f.Rules+f.Eligible)
	t.sum.Distinct += float64(d.Sources) / float64(d.Picks)
	t.sum.Saturated += float64(d.Saturated) / float64(d.Picks)
	for i, s := range d.Signals {
		t.sum.Active[i] += float64(s.Active) / float64(d.Picks)
		t.sum.Changed[i] += float64(s.Changed) / float64(min(10, d.Picks))
	}
}

func (t rankTotals) release() *rankRates {
	if t.accounts < minAccounts || t.picks < minPicks {
		return nil
	}
	percent := func(sum float64) float64 { return 5 * math.Round(20*sum/float64(t.accounts)) }
	rates := rankRates{Trained: percent(t.sum.Trained), Distinct: percent(t.sum.Distinct), Saturated: percent(t.sum.Saturated), Eligible: percent(t.sum.Eligible)}
	rates.Exploration = percent(t.sum.Exploration)
	rates.Requested = percent(t.sum.Requested)
	rates.Shadow = percent(t.sum.Shadow)
	for i := range rates.Active {
		rates.Active[i] = percent(t.sum.Active[i])
		rates.Changed[i] = percent(t.sum.Changed[i])
	}
	return &rates
}

// Read only the typed summaries in existing databases. Do not create user
// spaces, migrate dormant accounts or keep an open connection per user.
func collectRankSamples(path string, pending map[string]*rankTotals) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(absolute); os.IsNotExist(err) {
		return nil
	}
	u := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}
	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer conn.Close()
	var enabled, outcomes bool
	if err := conn.QueryRow(`SELECT EXISTS(SELECT 1 FROM settings WHERE key='share_rank_stats' AND value='true'), EXISTS(SELECT 1 FROM settings WHERE key='share_outcomes' AND value='true')`).Scan(&enabled, &outcomes); err != nil {
		return err
	}
	if outcomes {
		if err := collectOutcomes(conn, pending); err != nil {
			return err
		}
	}
	if !enabled {
		return nil
	}
	rows, err := conn.Query(`SELECT week,summary,version FROM rank_samples WHERE version IN (?,?)`, rankingVersion, baselineVersion)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var week, raw, version string
		if err := rows.Scan(&week, &raw, &version); err != nil {
			return err
		}
		if total := pending[week]; total != nil {
			var d rankDiagnostics
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				return err
			}
			if version == baselineVersion {
				if total.baseline == nil {
					total.baseline = &rankTotals{}
				}
				total = total.baseline
			}
			total.add(d)
		}
	}
	return rows.Err()
}

type weeklyRankReport struct {
	Week    string     `json:"week"`
	Version string     `json:"version"`
	Rates   *rankRates `json:"rates"`
}

// Freeze both successful and suppressed releases. Repeated requests, changed
// participation and account deletion must not expose before/after differences.
func (s *Server) rankReports(current time.Time) ([]weeklyRankReport, error) {
	pending := map[string]*rankTotals{}
	for i := 1; i <= reportWeeks; i++ {
		pending[current.AddDate(0, 0, -7*i).Format(time.DateOnly)] = &rankTotals{}
	}
	for week := range pending {
		var exists bool
		err := s.sysDB.analytics.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM rank_reports WHERE week=? AND version=?)`, week, rankingVersion).Scan(&exists)
		if err != nil {
			return nil, err
		}
		if exists {
			delete(pending, week)
		}
	}
	if len(pending) > 0 {
		if err := s.publishRanks(pending); err != nil {
			return nil, err
		}
	}
	start := current.AddDate(0, 0, -7*reportWeeks).Format(time.DateOnly)
	rows, err := s.sysDB.analytics.sql.Query(`SELECT week,version,report FROM rank_reports WHERE week>=? AND week<? ORDER BY week DESC,version`, start, current.Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []weeklyRankReport
	for rows.Next() {
		var report weeklyRankReport
		var raw string
		if err := rows.Scan(&report.Week, &report.Version, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &report.Rates); err != nil {
			return nil, err
		}
		reports = append(reports, report)
	}
	return reports, rows.Err()
}

func (s *Server) publishRanks(pending map[string]*rankTotals) error {
	users, err := s.sysDB.ListUsers()
	if err != nil {
		return err
	}
	for _, user := range users {
		if err := collectRankSamples(s.spaces.UserDBPath(user), pending); err != nil {
			return err
		}
	}
	for week, totals := range pending {
		if totals.baseline != nil && totals.baseline.release() != nil {
			old, err := json.Marshal(totals.baseline.release())
			if err != nil {
				return err
			}
			if _, err = s.sysDB.analytics.sql.Exec(`INSERT OR IGNORE INTO rank_reports(week,version,report) VALUES(?,?,?)`, week, baselineVersion, string(old)); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(totals.weeklyRelease())
		if err != nil {
			return err
		}
		if _, err := s.sysDB.analytics.sql.Exec(`INSERT OR IGNORE INTO rank_reports(week,version,report) VALUES(?,?,?)`, week, rankingVersion, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleRankHealth(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	w.Header().Set("Cache-Control", "no-store")
	reports, err := s.rankReports(rankWeek(time.Now()))
	if err != nil {
		writeErr(w, 500, "Could not prepare ranking report")
		return
	}
	writeJSON(w, 200, map[string]any{"reports": reports})
}
