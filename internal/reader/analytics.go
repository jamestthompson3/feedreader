package reader

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"sync"
	"time"
)

// Only fixed operations and daily totals belong here. Never accept an account,
// URL, content identifier, request path, error message or arbitrary label.
const analyticsSchema = `
CREATE TABLE IF NOT EXISTS rank_reports (
    week TEXT NOT NULL, version TEXT NOT NULL, report TEXT NOT NULL,
    PRIMARY KEY(week,version)
);
CREATE TABLE IF NOT EXISTS daily_operations (
    day TEXT NOT NULL,
    operation TEXT NOT NULL CHECK(operation IN ('pool_refresh','pool_partial','pool_feed','pool_index','garden_rank','bootstrap_build','bootstrap_cache')),
    runs INTEGER NOT NULL, failures INTEGER NOT NULL, total_us INTEGER NOT NULL,
    max_us INTEGER NOT NULL, items INTEGER NOT NULL,
    PRIMARY KEY(day,operation)
);`

type operationKey struct {
	Day       string `json:"day"`
	Operation string `json:"operation"`
}

type operationTotals struct {
	Runs     int64 `json:"runs"`
	Failures int64 `json:"failures"`
	TotalUS  int64 `json:"total_us"`
	MaxUS    int64 `json:"max_us"`
	Items    int64 `json:"items"`
}

func (t operationTotals) plus(v operationTotals) operationTotals {
	return operationTotals{Runs: t.Runs + v.Runs, Failures: t.Failures + v.Failures, Items: t.Items + v.Items, TotalUS: t.TotalUS + v.TotalUS, MaxUS: max(t.MaxUS, v.MaxUS)}
}

type operationRow struct {
	operationKey
	operationTotals
}

type analyticsDB struct {
	sql        *sql.DB
	mu         sync.Mutex
	pending    map[operationKey]operationTotals
	flushMu    sync.Mutex
	stop, done chan struct{}
}

func openAnalytics(systemPath string, system *sql.DB) (*analyticsDB, error) {
	path := filepath.Join(filepath.Dir(systemPath), "analytics.db")
	if systemPath == ":memory:" {
		path = systemPath
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	if _, err = conn.Exec(`PRAGMA busy_timeout=3000; PRAGMA journal_mode=WAL;` + analyticsSchema); err == nil {
		err = copyReleasedReports(system, conn)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	a := &analyticsDB{sql: conn, pending: make(map[operationKey]operationTotals), stop: make(chan struct{}), done: make(chan struct{})}
	go a.run()
	return a, nil
}

// Preserve frozen releases, including suppressed weeks, across upgrades. Only
// the old aggregate rows are copied, never the account or authentication tables.
func copyReleasedReports(system, dest *sql.DB) error {
	var exists bool
	if err := system.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='rank_reports')`).Scan(&exists); err != nil || !exists {
		return err
	}
	rows, err := system.Query(`SELECT week,version,report FROM rank_reports`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var week, version, report string
		if err := rows.Scan(&week, &version, &report); err != nil {
			return err
		}
		if _, err := dest.Exec(`INSERT OR IGNORE INTO rank_reports VALUES(?,?,?)`, week, version, report); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (a *analyticsDB) run() {
	defer close(a.done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-a.stop:
			return
		case <-ticker.C:
			if err := a.flush(time.Now()); err != nil {
				log.Print("could not save daily health totals; will retry")
			}
		}
	}
}

func (a *analyticsDB) close() error {
	close(a.stop)
	<-a.done
	return errors.Join(a.flush(time.Now()), a.sql.Close())
}

func (a *analyticsDB) observe(operation string, start time.Time, failed bool, items int) {
	if a == nil {
		return
	}
	now := time.Now()
	key := operationKey{now.UTC().Format(time.DateOnly), operation}
	micros := now.Sub(start).Microseconds()
	sample := operationTotals{Runs: 1, TotalUS: micros, MaxUS: micros, Items: int64(items)}
	if failed {
		sample.Failures = 1
		sample.Items = 0
	}
	a.mu.Lock()
	a.pending[key] = a.pending[key].plus(sample)
	a.mu.Unlock()
}

// Swap the counters before doing SQLite I/O so a slow disk cannot stall readers.
func (a *analyticsDB) flush(now time.Time) error {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	a.mu.Lock()
	batch := a.pending
	a.pending = make(map[operationKey]operationTotals)
	a.mu.Unlock()
	cutoff := now.UTC().AddDate(0, 0, -89).Format(time.DateOnly)
	err := a.persist(batch, cutoff)
	if err == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, v := range batch {
		if k.Day >= cutoff {
			a.pending[k] = a.pending[k].plus(v)
		}
	}
	return err
}

func (a *analyticsDB) persist(batch map[operationKey]operationTotals, cutoff string) error {
	tx, err := a.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range batch {
		_, err = tx.Exec(`INSERT INTO daily_operations VALUES(?,?,?,?,?,?,?) ON CONFLICT(day,operation) DO UPDATE SET
		runs=runs+excluded.runs, failures=failures+excluded.failures,total_us=total_us+excluded.total_us,
		max_us=max(max_us,excluded.max_us), items=items+excluded.items`, k.Day, k.Operation, v.Runs, v.Failures, v.TotalUS, v.MaxUS, v.Items)
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`DELETE FROM daily_operations WHERE day<?`, cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *analyticsDB) recent(now time.Time) ([]operationRow, error) {
	if err := a.flush(now); err != nil {
		return nil, err
	}
	rows, err := a.sql.Query(`SELECT day,operation,runs,failures,total_us,max_us,items FROM daily_operations WHERE day>=? ORDER BY day DESC,operation`, now.UTC().AddDate(0, 0, -6).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []operationRow{}
	for rows.Next() {
		var r operationRow
		if err := rows.Scan(&r.Day, &r.Operation, &r.Runs, &r.Failures, &r.TotalUS, &r.MaxUS, &r.Items); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertPosts counts writes, including updates to existing posts, not unique new stories.
func (d *DB) indexFeed(feedID int64, posts []Post) (int, error) {
	start := time.Now()
	n, err := d.UpsertPosts(feedID, posts)
	if len(posts) > 0 {
		d.poolMetrics.observe("pool_index", start, err != nil, n)
	}
	return n, err
}

func (s *Server) handleSystemHealth(w http.ResponseWriter, r *http.Request, sp *UserSpace) {
	w.Header().Set("Cache-Control", "no-store")
	now := time.Now().UTC()
	operations, err := s.sysDB.analytics.recent(now)
	if err != nil {
		writeErr(w, 500, "Could not load system health")
		return
	}
	var feeds, posts, unhealthy, stale int
	err = s.discoveryDB.sql.QueryRow(`SELECT count(*),(SELECT count(*) FROM posts),count(*) FILTER(WHERE fetch_error<>''),count(*) FILTER(WHERE last_fetched_at IS NULL OR last_fetched_at<?) FROM feeds`, now.Add(-24*time.Hour).Format(time.RFC3339)).Scan(&feeds, &posts, &unhealthy, &stale)
	if err != nil {
		writeErr(w, 500, "Could not check the Discovery pool")
		return
	}
	writeJSON(w, 200, map[string]any{"operations": operations, "feeds": feeds, "posts": posts, "unhealthy": unhealthy, "stale": stale, "refresh": s.discoveryRefresh.Snapshot()})
}
