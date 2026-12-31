package reader

import (
	"database/sql"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Also expire data for dormant accounts. Only touch existing account files
// with the recommendation schema; do not open full user spaces or migrate
// older databases here. The normal bootstrap handles newly active accounts.
func pruneAccount(path string, now time.Time) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err = conn.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		return err
	}
	var migrated bool
	if err := conn.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='rank_views')`).Scan(&migrated); err != nil || !migrated {
		return err
	}
	return (&DB{sql: conn}).pruneLearning(now)
}

func (s *SystemDB) startRetention(server *Server) {
	s.retentionOnce.Do(func() {
		s.retentionStop = make(chan struct{})
		s.retentionDone = make(chan struct{})
		go func() {
			defer close(s.retentionDone)
			for {
				now := time.Now().UTC()
				users, err := s.ListUsers()
				failed := err != nil
				for _, u := range users {
					select {
					case <-s.retentionStop:
						return
					default:
					}
					if err := pruneAccount(server.spaces.UserDBPath(u), now); err != nil {
						failed = true
					}
				}
				if _, err := server.rankReports(rankWeek(now)); err != nil {
					log.Print("could not release weekly ranking reports; will retry")
				}
				if failed {
					log.Print("recommendation retention incomplete; will retry on next sweep")
				}
				select {
				case <-s.retentionStop:
					return
				case <-time.After(time.Until(now.Truncate(24 * time.Hour).Add(24 * time.Hour))):
				}
			}
		}()
	})
}
