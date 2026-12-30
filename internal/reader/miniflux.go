package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	SettingMinifluxURL      = "miniflux_url"
	SettingMinifluxAPIKey   = "miniflux_api_key"
	SettingMinifluxPushRead = "miniflux_push_read"
)

type MinifluxConfig struct {
	Configured    bool   `json:"configured"`
	URL           string `json:"url"`
	PushReadState bool   `json:"push_read_state"`
}

type MinifluxSyncResult struct {
	FeedsMatched   int `json:"feeds_matched"`
	FeedsImported  int `json:"feeds_imported"`
	EntriesChecked int `json:"entries_checked"`
	PostsMatched   int `json:"posts_matched"`
	MarkedRead     int `json:"marked_read"`
	MarkedUnread   int `json:"marked_unread"`
	StarredSynced  int `json:"starred_synced"`
}

func GetMinifluxConfig(db *DB) MinifluxConfig {
	s, _ := db.GetSettings()
	u := strings.TrimSpace(s[SettingMinifluxURL])
	k := strings.TrimSpace(s[SettingMinifluxAPIKey])
	push := strings.EqualFold(s[SettingMinifluxPushRead], "true")
	return MinifluxConfig{Configured: u != "" && k != "", URL: u, PushReadState: push}
}

func SaveMinifluxConfig(db *DB, rawURL, apiKey string, pushRead bool) MinifluxConfig {
	clean := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if clean != "" && !strings.HasPrefix(clean, "http://") && !strings.HasPrefix(clean, "https://") {
		clean = "https://" + clean
	}
	_ = db.UpdateSetting(SettingMinifluxURL, clean)
	_ = db.UpdateSetting(SettingMinifluxAPIKey, strings.TrimSpace(apiKey))
	if pushRead {
		_ = db.UpdateSetting(SettingMinifluxPushRead, "true")
	} else {
		_ = db.UpdateSetting(SettingMinifluxPushRead, "false")
	}
	return GetMinifluxConfig(db)
}

func ClearMinifluxConfig(db *DB) {
	_ = db.DeleteSettings([]string{SettingMinifluxURL, SettingMinifluxAPIKey, SettingMinifluxPushRead})
}

type mfFeed struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	FeedURL   string `json:"feed_url"`
	SiteURL   string `json:"site_url"`
	CheckedAt string `json:"checked_at"`
	Category  *struct {
		Title string `json:"title"`
	} `json:"category"`
}

type mfEntry struct {
	ID          int64    `json:"id"`
	FeedID      int64    `json:"feed_id"`
	Hash        string   `json:"hash"`
	Title       string   `json:"title"`
	URL         string   `json:"url"`
	Author      string   `json:"author"`
	Content     string   `json:"content"`
	Status      string   `json:"status"`
	Starred     bool     `json:"starred"`
	PublishedAt string   `json:"published_at"`
	ChangedAt   string   `json:"changed_at"`
	Tags        []string `json:"tags"`
	Feed        *mfFeed  `json:"feed"`
}

type mfEntriesResp struct {
	Total   int       `json:"total"`
	Entries []mfEntry `json:"entries"`
}

func normalizeMatchURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.ToLower(s)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	path := strings.TrimRight(u.Path, "/")
	q := ""
	if u.RawQuery != "" {
		q = "?" + u.RawQuery
	}
	return host + path + q
}

func SyncFromMiniflux(
	ctx context.Context,
	db *DB,
	client *http.Client,
	baseURL, apiKey string,
	importMissingFeeds bool,
	maxEntries int,
) (MinifluxSyncResult, error) {
	cleanURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasPrefix(cleanURL, "http://") && !strings.HasPrefix(cleanURL, "https://") {
		cleanURL = "https://" + cleanURL
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	var mfFeeds []mfFeed
	if err := mfGetJSON(ctx, client, cleanURL+"/v1/feeds", apiKey, &mfFeeds); err != nil {
		return MinifluxSyncResult{}, err
	}

	localFeeds, err := db.ListFeeds()
	if err != nil {
		return MinifluxSyncResult{}, err
	}
	localByFeed := map[string]Feed{}
	localBySite := map[string]Feed{}
	for _, f := range localFeeds {
		localByFeed[normalizeMatchURL(f.FeedURL)] = f
		if f.SiteURL != "" {
			localBySite[normalizeMatchURL(f.SiteURL)] = f
		}
	}

	type feedPair struct {
		mf       mfFeed
		localFID int64
	}
	var pairs []feedPair
	seenLocal := map[int64]bool{}
	importedFeeds := 0

	for _, mf := range mfFeeds {
		nf := normalizeMatchURL(mf.FeedURL)
		ns := normalizeMatchURL(mf.SiteURL)
		local, ok := localByFeed[nf]
		if !ok && ns != "" {
			local, ok = localBySite[ns]
		}
		if !ok && importMissingFeeds && mf.FeedURL != "" {
			cat := ""
			if mf.Category != nil {
				cat = mf.Category.Title
			}
			var created bool
			local, created, err = db.UpsertFeed(mf.FeedURL, firstNonEmpty(mf.Title, mf.FeedURL), mf.SiteURL, "", cat, LevelRegular)
			if err == nil {
				ok = true
				localByFeed[nf] = local
				if created {
					importedFeeds++
				}
			}
		}
		if ok && !seenLocal[local.ID] {
			seenLocal[local.ID] = true
			pairs = append(pairs, feedPair{mf: mf, localFID: local.ID})
		}
	}

	perFeedCap := 200
	if len(pairs) > 0 {
		perFeedCap = max(100, min(500, maxEntries/len(pairs)))
	}

	var mu sync.Mutex
	var allUpdates []MinifluxStateUpdate
	entriesChecked := 0
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup

	for _, pair := range pairs {
		wg.Add(1)
		go func(pr feedPair) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			unread, _ := fetchMFFeedEntries(ctx, client, cleanURL, apiKey, pr.mf.ID, "unread", 500)
			read, _ := fetchMFFeedEntries(ctx, client, cleanURL, apiKey, pr.mf.ID, "read", perFeedCap)

			localPosts, err := db.ListPostsForFeed(pr.localFID, 500)
			if err != nil {
				return
			}
			byURL := map[string]Post{}
			byTitle := map[string]Post{}
			for _, p := range localPosts {
				if nu := normalizeMatchURL(p.URL); nu != "" {
					byURL[nu] = p
				}
				if lt := strings.ToLower(strings.TrimSpace(p.Title)); lt != "" {
					if _, exists := byTitle[lt]; !exists {
						byTitle[lt] = p
					}
				}
			}

			matchPost := func(e mfEntry) (Post, bool) {
				if nu := normalizeMatchURL(e.URL); nu != "" {
					if p, ok := byURL[nu]; ok {
						return p, true
					}
				}
				if lt := strings.ToLower(strings.TrimSpace(e.Title)); lt != "" {
					if p, ok := byTitle[lt]; ok {
						return p, true
					}
				}
				return Post{}, false
			}

			feedUpd := map[int64]MinifluxStateUpdate{}
			apply := func(list []mfEntry, status string) {
				for _, e := range list {
					p, ok := matchPost(e)
					if !ok {
						continue
					}
					eid := e.ID
					feedUpd[p.ID] = MinifluxStateUpdate{
						PostID:          p.ID,
						MinifluxEntryID: &eid,
						Status:          status,
						Starred:         e.Starred,
						OpenedAt:        firstNonEmpty(e.ChangedAt, e.PublishedAt),
					}
				}
			}
			apply(read, "read")
			apply(unread, "unread")

			if checkedT, err := parseISO(pr.mf.CheckedAt); err == nil {
				for _, p := range localPosts {
					if _, handled := feedUpd[p.ID]; handled {
						continue
					}
					if p.PublishedAt != nil {
						if pubT, err := parseISO(*p.PublishedAt); err == nil && !pubT.After(checkedT) {
							feedUpd[p.ID] = MinifluxStateUpdate{
								PostID:          p.ID,
								MinifluxEntryID: p.MinifluxEntryID,
								Status:          "read",
								OpenedAt:        *p.PublishedAt,
							}
						}
					}
				}
			}

			mu.Lock()
			entriesChecked += len(unread) + len(read)
			for _, u := range feedUpd {
				allUpdates = append(allUpdates, u)
			}
			mu.Unlock()
		}(pair)
	}
	wg.Wait()

	// Pull ALL starred (saved) entries from Miniflux, importing older saved items if absent locally
	mfFeedMap := map[int64]mfFeed{}
	mfToLocal := map[int64]int64{}
	for _, f := range mfFeeds {
		mfFeedMap[f.ID] = f
	}
	for _, pr := range pairs {
		mfToLocal[pr.mf.ID] = pr.localFID
	}

	starred, _ := fetchMFStarredEntries(ctx, client, cleanURL, apiKey, 1000)
	entriesChecked += len(starred)
	if len(starred) > 0 {
		allLocal, _ := db.ListAllPostsMeta(15000)
		globalByURL := map[string]int64{}
		byFeedTitle := map[string]int64{}
		for _, p := range allLocal {
			if nu := normalizeMatchURL(p.URL); nu != "" {
				globalByURL[nu] = p.ID
			}
			if lt := strings.ToLower(strings.TrimSpace(p.Title)); lt != "" {
				byFeedTitle[fmt.Sprintf("%d:%s", p.FeedID, lt)] = p.ID
			}
		}

		for _, e := range starred {
			localFID := mfToLocal[e.FeedID]
			nu := normalizeMatchURL(e.URL)
			lt := strings.ToLower(strings.TrimSpace(e.Title))

			postID := int64(0)
			if nu != "" {
				postID = globalByURL[nu]
			}
			if postID == 0 && localFID != 0 && lt != "" {
				postID = byFeedTitle[fmt.Sprintf("%d:%s", localFID, lt)]
			}

			if postID == 0 {
				if localFID == 0 {
					ef := e.Feed
					if ef == nil {
						if f, ok := mfFeedMap[e.FeedID]; ok {
							ef = &f
						}
					}
					fURL := fmt.Sprintf("miniflux://feed/%d", e.FeedID)
					fTitle, fSite := fURL, ""
					if ef != nil {
						fURL = firstNonEmpty(ef.FeedURL, fURL)
						fTitle = firstNonEmpty(ef.Title, fURL)
						fSite = ef.SiteURL
					}
					row, _, err := db.UpsertFeed(fURL, fTitle, fSite, "", "", LevelBookmark)
					if err == nil {
						localFID = row.ID
						mfToLocal[e.FeedID] = localFID
					}
				}
				if localFID != 0 {
					cleanHTML := SanitizeHTML(e.Content, e.URL)
					summary, wc := ExtractTextStats(cleanHTML)
					guid := firstNonEmpty(e.Hash, e.URL, fmt.Sprintf("miniflux:%d", e.ID))
					var pub *string
					if e.PublishedAt != "" {
						s := e.PublishedAt
						pub = &s
					}
					_, _ = db.UpsertPosts(localFID, []Post{{
						GUID:        guid,
						Title:       firstNonEmpty(e.Title, "(Untitled)"),
						URL:         e.URL,
						Author:      e.Author,
						PublishedAt: pub,
						Summary:     summary,
						ContentHTML: cleanHTML,
						WordCount:   wc,
						Tags:        e.Tags,
					}})
					recent, _ := db.ListPostsForFeed(localFID, 20)
					for _, rp := range recent {
						if rp.GUID == guid || (nu != "" && normalizeMatchURL(rp.URL) == nu) {
							postID = rp.ID
							if nu != "" {
								globalByURL[nu] = postID
							}
							break
						}
					}
				}
			}

			if postID != 0 {
				effStatus := "read"
				if e.Status == "unread" {
					effStatus = "unread"
				}
				eid := e.ID
				allUpdates = append(allUpdates, MinifluxStateUpdate{
					PostID:          postID,
					MinifluxEntryID: &eid,
					Status:          effStatus,
					Starred:         true,
					OpenedAt:        firstNonEmpty(e.ChangedAt, e.PublishedAt),
				})
			}
		}
	}

	mRead, mUnread, sSynced, err := db.ApplyMinifluxStates(allUpdates)
	if err != nil {
		return MinifluxSyncResult{}, err
	}
	return MinifluxSyncResult{
		FeedsMatched:   len(pairs),
		FeedsImported:  importedFeeds,
		EntriesChecked: entriesChecked,
		PostsMatched:   len(allUpdates),
		MarkedRead:     mRead,
		MarkedUnread:   mUnread,
		StarredSynced:  sSynced,
	}, nil
}

func PushReadStatusToMiniflux(db *DB, client *http.Client, entryID int64, status string) {
	s, _ := db.GetSettings()
	if !strings.EqualFold(s[SettingMinifluxPushRead], "true") || entryID == 0 {
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s[SettingMinifluxURL]), "/")
	apiKey := strings.TrimSpace(s[SettingMinifluxAPIKey])
	if baseURL == "" || apiKey == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"entry_ids": []int64{entryID}, "status": status})
	req, err := http.NewRequest(http.MethodPut, baseURL+"/v1/entries", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("X-Auth-Token", apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func PushSavedStatusToMiniflux(db *DB, client *http.Client, entryID int64, saved bool) {
	s, _ := db.GetSettings()
	if !strings.EqualFold(s[SettingMinifluxPushRead], "true") || entryID == 0 {
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s[SettingMinifluxURL]), "/")
	apiKey := strings.TrimSpace(s[SettingMinifluxAPIKey])
	if baseURL == "" || apiKey == "" {
		return
	}
	var cur mfEntry
	if err := mfGetJSON(context.Background(), client, fmt.Sprintf("%s/v1/entries/%d", baseURL, entryID), apiKey, &cur); err != nil {
		return
	}
	if cur.Starred == saved {
		return
	}
	req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/v1/entries/%d/bookmark", baseURL, entryID), nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Auth-Token", apiKey)
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func fetchMFFeedEntries(ctx context.Context, client *http.Client, baseURL, apiKey string, mfFeedID int64, status string, maxCount int) ([]mfEntry, error) {
	var out []mfEntry
	offset := 0
	for offset < maxCount {
		limit := min(100, maxCount-offset)
		u := fmt.Sprintf("%s/v1/feeds/%d/entries?status=%s&limit=%d&offset=%d&order=published_at&direction=desc",
			baseURL, mfFeedID, status, limit, offset)
		var resp mfEntriesResp
		if err := mfGetJSON(ctx, client, u, apiKey, &resp); err != nil {
			return out, err
		}
		if len(resp.Entries) == 0 {
			break
		}
		out = append(out, resp.Entries...)
		offset += len(resp.Entries)
		if offset >= resp.Total {
			break
		}
	}
	return out, nil
}

func fetchMFStarredEntries(ctx context.Context, client *http.Client, baseURL, apiKey string, maxCount int) ([]mfEntry, error) {
	var out []mfEntry
	offset := 0
	for offset < maxCount {
		limit := min(100, maxCount-offset)
		u := fmt.Sprintf("%s/v1/entries?starred=true&limit=%d&offset=%d&order=published_at&direction=desc",
			baseURL, limit, offset)
		var resp mfEntriesResp
		if err := mfGetJSON(ctx, client, u, apiKey, &resp); err != nil {
			return out, err
		}
		if len(resp.Entries) == 0 {
			break
		}
		out = append(out, resp.Entries...)
		offset += len(resp.Entries)
		if offset >= resp.Total {
			break
		}
	}
	return out, nil
}

func mfGetJSON(ctx context.Context, client *http.Client, target, apiKey string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Auth-Token", apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("miniflux rejected the API key (401 Unauthorized)")
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, target)
	}
	return json.NewDecoder(resp.Body).Decode(dest)
}

func parseISO(ts string) (time.Time, error) {
	if ts == "" {
		return time.Time{}, fmt.Errorf("empty")
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, ts)
}

func parseFloatSetting(s map[string]string, key string, fallback float64) float64 {
	if v, err := strconv.ParseFloat(s[key], 64); err == nil {
		return v
	}
	return fallback
}

func parseIntSetting(s map[string]string, key string, fallback int) int {
	if v, err := strconv.Atoi(s[key]); err == nil {
		return v
	}
	return fallback
}
