package reader

import (
	"context"
	"log"
	"time"
)

// minPoolSubscribers is how many opted-in readers a feed needs before it joins
// the shared pool. A feed one person reads never leaves their database, so the
// pool cannot reveal anyone's subscriptions.
const minPoolSubscribers = 2

// poolSyncEvery is how often subscriptions are re-checked against the pool.
const poolSyncEvery = 15 * time.Minute

// sharedSubscriptionFeeds returns the feeds that at least minPoolSubscribers
// opted-in users subscribe to. Counts stay in memory; nothing about them is
// stored or returned.
func sharedSubscriptionFeeds(users []User, spaces *SpaceManager) ([]Feed, error) {
	counts := map[string]int{}
	feeds := map[string]Feed{}
	for _, u := range users {
		sp, err := spaces.Get(u)
		if err != nil {
			return nil, err
		}
		shared, err := optedInSubscriptions(sp)
		if err != nil {
			return nil, err
		}
		for _, f := range shared {
			counts[f.FeedURL]++
			feeds[f.FeedURL] = f
		}
	}
	shared := []Feed{}
	for url, n := range counts {
		if n >= minPoolSubscribers {
			shared = append(shared, feeds[url])
		}
	}
	return shared, nil
}

// optedInSubscriptions returns the user's subscription feeds when they have
// opted in to sharing them, and nil otherwise.
func optedInSubscriptions(sp *UserSpace) ([]Feed, error) {
	settings, err := sp.DB.GetSettings()
	if err != nil || settings["share_subscriptions"] != "true" {
		return nil, err
	}
	feeds, err := sp.DB.ListFeeds()
	if err != nil {
		return nil, err
	}
	shared := []Feed{}
	for _, f := range feeds {
		if !f.Level.IsDiscoveryPool() {
			shared = append(shared, f)
		}
	}
	return shared, nil
}

// syncSubscriptionsToPool makes the shared pool match the set of feeds that
// enough opted-in users subscribe to, and reports whether it succeeded.
// Synced feeds carry no contributor, so a reader cannot tell who else reads
// them, and nobody can remove one by hand.
func (s *Server) syncSubscriptionsToPool() (ok bool) {
	if err := s.reconcileSubscriptionPool(); err != nil {
		log.Printf("could not sync subscriptions to the shared pool: %v", err)
		return false
	}
	return true
}

// refreshSharedPool syncs opted-in subscriptions into the shared pool, then
// refreshes the pool in the background unless a refresh is already running.
func (s *Server) refreshSharedPool() {
	if !s.syncSubscriptionsToPool() {
		return
	}
	if s.discoveryRefresh.Snapshot().Running {
		return
	}
	s.fetcher.RefreshFeeds(context.Background(), s.discoveryDB, s.discoveryRefresh, nil, s.spaces.InvalidateAllBootstraps)
}

// startPoolSync keeps the pool in step with opted-in subscriptions for the
// life of the server. It waits out a running pool refresh so a feed is never
// removed while it is being fetched.
func (s *Server) startPoolSync() {
	go func() {
		for range time.Tick(poolSyncEvery) {
			s.refreshSharedPool()
		}
	}()
}

func (s *Server) reconcileSubscriptionPool() error {
	users, err := s.sysDB.ListUsers()
	if err != nil {
		return err
	}
	shared, err := sharedSubscriptionFeeds(users, s.spaces)
	if err != nil {
		return err
	}
	wanted := map[string]Feed{}
	for _, f := range shared {
		wanted[f.FeedURL] = f
	}
	existing, err := s.discoveryDB.ListFeeds()
	if err != nil {
		return err
	}
	for _, pf := range existing {
		_, keep := wanted[pf.FeedURL]
		if pf.IsSyncedPool() && !keep {
			if _, err := s.discoveryDB.DeleteFeed(pf.ID); err != nil {
				return err
			}
		}
	}
	for url, f := range wanted {
		if _, _, err := s.discoveryDB.UpsertFeed(url, f.Title, f.SiteURL, "", syncedPoolFolder, LevelPool); err != nil {
			return err
		}
	}
	return nil
}
