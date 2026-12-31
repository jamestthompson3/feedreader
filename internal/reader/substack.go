package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	SubstackCategoryPrefix = "substack:category:"
	SubstackRecsPrefix     = "substack:recs:"
)

var (
	substackShortRe = regexp.MustCompile(`(?i)^substack:(?:category:)?([a-z0-9-]+)$`)
	substackRecsRe  = regexp.MustCompile(`(?i)^substack:recs:(.+)$`)
)

type substackCategory struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type substackPub struct {
	Name         string `json:"name"`
	Subdomain    string `json:"subdomain"`
	CustomDomain string `json:"custom_domain"`
}

func (p substackPub) BaseURL() string {
	dom := strings.TrimSpace(p.CustomDomain)
	if dom == "" && p.Subdomain != "" {
		dom = strings.TrimSpace(p.Subdomain) + ".substack.com"
	}
	if dom == "" {
		return ""
	}
	dom = strings.TrimPrefix(strings.TrimPrefix(dom, "https://"), "http://")
	return "https://" + strings.TrimRight(dom, "/")
}

type substackAPIPost struct {
	ID            int64  `json:"id"`
	PublicationID int64  `json:"publication_id"`
	Title         string `json:"title"`
	Subtitle      string `json:"subtitle"`
	Description   string `json:"description"`
	CanonicalURL  string `json:"canonical_url"`
	PostDate      string `json:"post_date"`
	Audience      string `json:"audience"`
	WordCount     int    `json:"wordcount"`
	BodyHTML      string `json:"body_html"`
	PublishedBylines []struct {
		Name string `json:"name"`
	} `json:"publishedBylines"`
}

var (
	ssCatMu    sync.Mutex
	ssCatCache map[string]substackCategory
)

// ParseSubstackDiscoveryInput recognizes "substack:<category>" or "substack:recs:<domain>".
func ParseSubstackDiscoveryInput(raw string) (feedURL, title string, ok bool) {
	s := strings.TrimSpace(raw)
	if m := substackRecsRe.FindStringSubmatch(s); m != nil {
		dom := extractHost(m[1])
		if dom == "" {
			return "", "", false
		}
		return SubstackRecsPrefix + dom, "Substack Recs: " + dom, true
	}
	if m := substackShortRe.FindStringSubmatch(s); m != nil {
		slug := strings.ToLower(m[1])
		if slug == "recs" {
			return "", "", false
		}
		disp := strings.ToUpper(slug[:1]) + slug[1:]
		return SubstackCategoryPrefix + slug, "Substack: " + disp, true
	}
	return "", "", false
}

func IsSubstackPoolURL(feedURL string) bool {
	return strings.HasPrefix(feedURL, SubstackCategoryPrefix) || strings.HasPrefix(feedURL, SubstackRecsPrefix)
}

// FetchSubstackPool fetches free recent posts for either a Substack category
// ("substack:category:<slug>") or a writer's recommendations ("substack:recs:<domain>").
func (f *Fetcher) FetchSubstackPool(ctx context.Context, db *DB, feed Feed) (int, error) {
	now := UTCNowISO()
	var pubs []substackPub
	var err error

	switch {
	case strings.HasPrefix(feed.FeedURL, SubstackCategoryPrefix):
		slug := strings.TrimPrefix(feed.FeedURL, SubstackCategoryPrefix)
		pubs, err = f.fetchSubstackCategoryPubs(ctx, slug, 12)
	case strings.HasPrefix(feed.FeedURL, SubstackRecsPrefix):
		dom := strings.TrimPrefix(feed.FeedURL, SubstackRecsPrefix)
		pubs, err = f.FetchSubstackRecommendations(ctx, "https://"+dom)
	default:
		return 0, fmt.Errorf("unsupported substack pool: %s", feed.FeedURL)
	}

	if err != nil {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, truncateErr(err.Error()))
		return 0, err
	}
	if len(pubs) == 0 {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, "no recommended publications found")
		return 0, nil
	}
	if len(pubs) > 15 {
		pubs = pubs[:15]
	}

	// Fetch latest 2 free posts from each recommended/rising publication concurrently
	var mu sync.Mutex
	var posts []Post
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup

	for _, pub := range pubs {
		baseURL := pub.BaseURL()
		if baseURL == "" {
			continue
		}
		wg.Add(1)
		go func(p substackPub, bURL string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			items := f.fetchSubstackPubFreePosts(ctx, bURL, p.Name, 2)
			mu.Lock()
			posts = append(posts, items...)
			mu.Unlock()
		}(pub, baseURL)
	}
	wg.Wait()

	_ = db.UpdateFeedFetchStatus(feed.ID, now, "")
	return db.indexFeed(feed.ID, posts)
}

func (f *Fetcher) fetchSubstackCategoryPubs(ctx context.Context, slug string, limit int) ([]substackPub, error) {
	cat, err := f.lookupSubstackCategory(ctx, slug)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("https://substack.com/api/v1/category/public/%d/rising", cat.ID)
	var payload struct {
		Publications []substackPub `json:"publications"`
	}
	if err := f.getJSON(ctx, u, &payload); err != nil {
		return nil, err
	}
	if len(payload.Publications) > limit {
		return payload.Publications[:limit], nil
	}
	return payload.Publications, nil
}

func (f *Fetcher) lookupSubstackCategory(ctx context.Context, slug string) (substackCategory, error) {
	ssCatMu.Lock()
	if ssCatCache != nil {
		cat, ok := ssCatCache[slug]
		ssCatMu.Unlock()
		if ok {
			return cat, nil
		}
		return substackCategory{}, fmt.Errorf("unknown Substack category %q", slug)
	}
	ssCatMu.Unlock()

	var cats []substackCategory
	if err := f.getJSON(ctx, "https://substack.com/api/v1/categories", &cats); err != nil {
		return substackCategory{}, err
	}
	m := make(map[string]substackCategory, len(cats))
	for _, c := range cats {
		m[strings.ToLower(c.Slug)] = c
	}
	ssCatMu.Lock()
	ssCatCache = m
	ssCatMu.Unlock()

	cat, ok := m[strings.ToLower(slug)]
	if !ok {
		return substackCategory{}, fmt.Errorf("unknown Substack category %q", slug)
	}
	return cat, nil
}

// FetchSubstackRecommendations resolves a publication's ID from /api/v1/posts?limit=1
// and fetches the writers it publicly recommends via /api/v1/recommendations/from/<id>.
func (f *Fetcher) FetchSubstackRecommendations(ctx context.Context, siteURL string) ([]substackPub, error) {
	base := strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}
	var postsWrap struct {
		Posts []substackAPIPost `json:"posts"`
	}
	if err := f.getJSON(ctx, base+"/api/v1/posts?limit=1", &postsWrap); err != nil || len(postsWrap.Posts) == 0 {
		return nil, fmt.Errorf("not a public Substack publication (%s)", base)
	}
	pubID := postsWrap.Posts[0].PublicationID
	if pubID == 0 {
		return nil, fmt.Errorf("could not determine Substack publication ID")
	}

	var recs []struct {
		RecommendedPublication substackPub `json:"recommendedPublication"`
	}
	if err := f.getJSON(ctx, fmt.Sprintf("%s/api/v1/recommendations/from/%d", base, pubID), &recs); err != nil {
		return nil, err
	}
	out := make([]substackPub, 0, len(recs))
	for _, r := range recs {
		if r.RecommendedPublication.BaseURL() != "" {
			out = append(out, r.RecommendedPublication)
		}
	}
	return out, nil
}

func (f *Fetcher) fetchSubstackPubFreePosts(ctx context.Context, baseURL, pubName string, limit int) []Post {
	var wrap struct {
		Posts []substackAPIPost `json:"posts"`
	}
	if err := f.getJSON(ctx, fmt.Sprintf("%s/api/v1/posts?limit=%d", baseURL, limit+3), &wrap); err != nil {
		return nil
	}
	var out []Post
	for _, sp := range wrap.Posts {
		// Skip paywalled-only posts so discovery only surfaces readable free essays
		if sp.Audience != "" && sp.Audience != "everyone" {
			continue
		}
		if sp.Title == "" || sp.CanonicalURL == "" {
			continue
		}
		author := pubName
		if len(sp.PublishedBylines) > 0 && sp.PublishedBylines[0].Name != "" {
			author = sp.PublishedBylines[0].Name
		}
		var pubAt *string
		if sp.PostDate != "" {
			if t, err := parseISO(sp.PostDate); err == nil {
				s := t.UTC().Format(time.RFC3339)
				pubAt = &s
			}
		}
		rawHTML := sp.BodyHTML
		if rawHTML == "" {
			rawHTML = firstNonEmpty(sp.Subtitle, sp.Description)
		}
		cleanHTML := SanitizeHTML(rawHTML, sp.CanonicalURL)
		summary, wc := ExtractTextStats(cleanHTML)
		if summary == "" {
			summary = firstNonEmpty(sp.Subtitle, sp.Description)
		}
		if sp.WordCount > wc {
			wc = sp.WordCount
		}
		out = append(out, Post{
			GUID:        fmt.Sprintf("substack:%d", sp.ID),
			Title:       strings.TrimSpace(sp.Title),
			URL:         sp.CanonicalURL,
			Author:      author,
			PublishedAt: pubAt,
			Summary:     summary,
			ContentHTML: cleanHTML,
			WordCount:   wc,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (f *Fetcher) getJSON(ctx context.Context, target string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := f.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, target)
	}
	return json.NewDecoder(resp.Body).Decode(dest)
}
