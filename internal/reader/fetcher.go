package reader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"
)

const (
	UserAgent    = "CalmFeedReader/0.2 (+https://github.com/local/calm-reader)"
	maxIconBytes = 262_144
)

var (
	wordRe          = regexp.MustCompile(`[\p{L}\p{N}'-]+`)
	ytChannelRe     = regexp.MustCompile(`(?i)youtube\.com/channel/(UC[\w-]+)`)
	ytChannelHTMLRe = regexp.MustCompile(`"(?:channelId|externalId|browseId)":"(UC[\w-]+)"`)
	ytVideoRe       = regexp.MustCompile(`(?i)(?:youtube\.com/watch\?v=|youtu\.be/|youtube\.com/shorts/)([\w-]{11})`)
	redditSubRe     = regexp.MustCompile(`(?i)^(?:https?://(?:www\.|old\.)?reddit\.com)?/?r/([A-Za-z0-9_]+)/?(?:\.rss)?$`)
	boilerplateRe   = regexp.MustCompile(`(?i)(nav|menu|sidebar|footer|header|comment|share|social|related|subscribe|newsletter|cookie|banner|popup|ad-|ads)`)
	audioExts       = []string{".mp3", ".m4a", ".ogg", ".opus", ".aac", ".wav", ".flac"}
	genericTitles   = map[string]bool{"rss": true, "atom": true, "feed": true, "rss feed": true, "atom feed": true}

	htmlPolicy = buildSanitizePolicy()
)

func buildSanitizePolicy() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowElements("details", "summary", "figure", "figcaption", "picture", "source", "math", "mrow", "mi", "mo", "mn", "msup", "msub", "mfrac", "msqrt", "mtext")
	p.AllowAttrs("id", "class", "role", "epub:type").Globally()
	p.AllowAttrs("loading", "decoding", "srcset", "sizes").OnElements("img", "source")
	p.AllowAttrs("target", "rel").OnElements("a")
	p.AllowAttrs("colspan", "rowspan").OnElements("td", "th")
	p.AllowDataURIImages()
	return p
}

// Fetcher owns a pooled HTTP client for fast concurrent feed & asset fetching.
type Fetcher struct {
	Client *http.Client
}

func NewFetcher() *Fetcher {
	return &Fetcher{
		Client: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     60 * time.Second,
			},
		},
	}
}

// SanitizeHTML cleans untrusted feed HTML, resolves relative URLs, and wraps tables for scrolling.
func SanitizeHTML(rawHTML, baseURL string) string {
	if strings.TrimSpace(rawHTML) == "" {
		return ""
	}
	cleaned := htmlPolicy.Sanitize(rawHTML)
	doc, err := html.Parse(strings.NewReader("<div>" + cleaned + "</div>"))
	if err != nil {
		return cleaned
	}

	var base *url.URL
	if baseURL != "" {
		base, _ = url.Parse(baseURL)
	}

	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "a":
				href := getAttr(n, "href")
				if href != "" && base != nil && !strings.HasPrefix(href, "#") && !strings.HasPrefix(href, "http://") && !strings.HasPrefix(href, "https://") && !strings.HasPrefix(href, "mailto:") {
					if u, err := base.Parse(href); err == nil {
						href = u.String()
						setAttr(n, "href", href)
					}
				}
				if href != "" && !strings.HasPrefix(href, "#") {
					setAttr(n, "target", "_blank")
					setAttr(n, "rel", "noopener noreferrer")
				}
			case "img":
				src := getAttr(n, "src")
				if src != "" && base != nil && !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "data:") {
					if u, err := base.Parse(src); err == nil {
						setAttr(n, "src", u.String())
					}
				}
				setAttr(n, "loading", "lazy")
				setAttr(n, "decoding", "async")
				delAttr(n, "width")
				delAttr(n, "height")
			case "table":
				// Wrap tables in <div class="table-scroll"> so wide tables never break layout
				if n.Parent != nil && !(n.Parent.Type == html.ElementNode && n.Parent.Data == "div" && strings.Contains(getAttr(n.Parent, "class"), "table-scroll")) {
					wrapper := &html.Node{
						Type: html.ElementNode,
						Data: "div",
						Attr: []html.Attribute{{Key: "class", Val: "table-scroll"}},
					}
					n.Parent.InsertBefore(wrapper, n)
					n.Parent.RemoveChild(n)
					wrapper.AppendChild(n)
					for c := n.FirstChild; c != nil; c = c.NextSibling {
						walk(c)
					}
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			walk(c)
			c = next
		}
	}
	walk(doc)

	// Render inner HTML of our outer <div>
	var out bytes.Buffer
	var findRoot func(*html.Node) *html.Node
	findRoot = func(n *html.Node) *html.Node {
		if n.Type == html.ElementNode && n.Data == "div" {
			return n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if r := findRoot(c); r != nil {
				return r
			}
		}
		return nil
	}
	if root := findRoot(doc); root != nil {
		for c := root.FirstChild; c != nil; c = c.NextSibling {
			_ = html.Render(&out, c)
		}
		return out.String()
	}
	return cleaned
}

func ExtractTextStats(htmlStr string) (summary string, wordCount int) {
	if htmlStr == "" {
		return "", 0
	}
	doc, err := html.Parse(strings.NewReader(htmlStr))
	if err != nil {
		return "", 0
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	text := strings.Join(strings.Fields(b.String()), " ")
	words := wordRe.FindAllString(text, -1)
	if len(text) > 260 {
		cut := text[:260]
		if idx := strings.LastIndex(cut, " "); idx > 100 {
			cut = cut[:idx]
		}
		summary = cut + "…"
	} else {
		summary = text
	}
	return summary, len(words)
}

// DiscoverFeedURL resolves a blog URL, feed URL, YouTube channel, r/subreddit, or substack:<category|recs:domain>.
func (f *Fetcher) DiscoverFeedURL(ctx context.Context, rawURL string) (feedURL, title string, err error) {
	target := strings.TrimSpace(rawURL)
	if ssURL, ssTitle, ok := ParseSubstackDiscoveryInput(target); ok {
		return ssURL, ssTitle, nil
	}
	if m := redditSubRe.FindStringSubmatch(target); m != nil {
		return fmt.Sprintf("https://www.reddit.com/r/%s.rss", m[1]), "r/" + m[1], nil
	}
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = "https://" + target
	}
	if m := ytChannelRe.FindStringSubmatch(target); m != nil {
		return "https://www.youtube.com/feeds/videos.xml?channel_id=" + m[1], "", nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	if strings.Contains(strings.ToLower(target), "youtube.com") {
		req.Header.Set("Cookie", "SOCS=CAI")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
	}

	resp, err := f.Client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", err
	}
	finalURL := resp.Request.URL.String()
	ct := strings.ToLower(resp.Header.Get("Content-Type"))

	// Check if already a valid RSS/Atom feed
	fp := gofeed.NewParser()
	if parsed, pErr := fp.Parse(bytes.NewReader(body)); pErr == nil && (len(parsed.Items) > 0 || (parsed.Title != "" && !strings.Contains(ct, "html"))) {
		return finalURL, strings.TrimSpace(parsed.Title), nil
	}

	if foundURL, foundTitle := findFeedLinkInHTML(body, finalURL); foundURL != "" {
		return foundURL, foundTitle, nil
	}

	// YouTube @handle fallback
	if strings.Contains(strings.ToLower(finalURL), "youtube.com") {
		if m := ytChannelHTMLRe.FindSubmatch(body); m != nil {
			pageTitle := strings.TrimSpace(strings.TrimSuffix(extractHTMLTitle(body), "- YouTube"))
			return "https://www.youtube.com/feeds/videos.xml?channel_id=" + string(m[1]), pageTitle, nil
		}
	}

	// Fallback: check site homepage if we were given a subpath article URL
	if u, uErr := url.Parse(finalURL); uErr == nil && u.Scheme != "" && u.Host != "" && !strings.Contains(strings.ToLower(u.Host), "youtube.com") {
		origin := u.Scheme + "://" + u.Host + "/"
		if strings.TrimRight(finalURL, "/") != strings.TrimRight(origin, "/") {
			if hReq, hErr := http.NewRequestWithContext(ctx, http.MethodGet, origin, nil); hErr == nil {
				hReq.Header.Set("User-Agent", UserAgent)
				if hResp, hErr := f.Client.Do(hReq); hErr == nil {
					defer hResp.Body.Close()
					if hResp.StatusCode < 400 {
						hBody, _ := io.ReadAll(io.LimitReader(hResp.Body, 1<<20))
						if foundURL, foundTitle := findFeedLinkInHTML(hBody, hResp.Request.URL.String()); foundURL != "" {
							return foundURL, foundTitle, nil
						}
					}
				}
			}
		}
	}

	return finalURL, extractHTMLTitle(body), nil
}

func findFeedLinkInHTML(body []byte, baseURL string) (string, string) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return "", ""
	}
	base, _ := url.Parse(baseURL)
	pageTitle := strings.TrimSpace(strings.TrimSuffix(extractHTMLTitle(body), "- YouTube"))
	feedTypes := map[string]bool{
		"application/rss+xml":  true,
		"application/atom+xml": true,
		"application/xml":      true,
		"text/xml":             true,
	}

	var foundURL, foundTitle string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if foundURL != "" {
			return
		}
		if n.Type == html.ElementNode && n.Data == "link" {
			rel := strings.ToLower(getAttr(n, "rel"))
			ltype := strings.ToLower(strings.Split(getAttr(n, "type"), ";")[0])
			href := strings.TrimSpace(getAttr(n, "href"))
			if strings.Contains(rel, "alternate") && feedTypes[strings.TrimSpace(ltype)] && href != "" {
				if base != nil {
					if u, err := base.Parse(href); err == nil {
						href = u.String()
					}
				}
				foundURL = href
				lt := strings.TrimSpace(getAttr(n, "title"))
				if lt == "" || genericTitles[strings.ToLower(lt)] {
					foundTitle = pageTitle
				} else {
					foundTitle = lt
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return foundURL, foundTitle
}

func extractHTMLTitle(body []byte) string {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return ""
	}
	var title string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if title != "" {
			return
		}
		if n.Type == html.ElementNode && n.Data == "title" && n.FirstChild != nil {
			title = strings.TrimSpace(n.FirstChild.Data)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return title
}

// FetchSingleFeed downloads, parses, sanitizes, and stores posts for one feed.
func (f *Fetcher) FetchSingleFeed(ctx context.Context, db *DB, feed Feed) (newPosts int, err error) {
	start := time.Now()
	defer func() { db.poolMetrics.observe("pool_feed", start, err != nil, 0) }()
	if IsSubstackPoolURL(feed.FeedURL) {
		return f.FetchSubstackPool(ctx, db, feed)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed.FeedURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/atom+xml, application/rss+xml, application/xml;q=0.9, */*;q=0.8")
	if feed.ETag != "" {
		req.Header.Set("If-None-Match", feed.ETag)
	}
	if feed.LastModified != "" {
		req.Header.Set("If-Modified-Since", feed.LastModified)
	}

	now := UTCNowISO()
	resp, err := f.Client.Do(req)
	if err != nil {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, truncateErr(err.Error()))
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, "")
		return 0, nil
	}
	if resp.StatusCode >= 400 {
		e := fmt.Errorf("HTTP %d", resp.StatusCode)
		_ = db.UpdateFeedFetchStatus(feed.ID, now, e.Error())
		return 0, e
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, truncateErr(err.Error()))
		return 0, err
	}

	fp := gofeed.NewParser()
	parsed, err := fp.Parse(bytes.NewReader(body))
	if err != nil {
		_ = db.UpdateFeedFetchStatus(feed.ID, now, truncateErr("Invalid feed: "+err.Error()))
		return 0, err
	}

	var newTitle *string
	if parsed.Title != "" && (feed.Title == "" || feed.Title == feed.FeedURL) {
		t := strings.TrimSpace(parsed.Title)
		newTitle = &t
	}
	siteURL := firstNonEmpty(parsed.Link, feed.SiteURL)
	desc := firstNonEmpty(parsed.Description, feed.Description)

	_ = db.UpdateFeedMeta(
		feed.ID, newTitle, siteURL, desc,
		resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"),
		now, "",
	)

	effectiveSite := firstNonEmpty(siteURL, feed.FeedURL)
	if feed.IconMime == "" {
		feedIconURL := ""
		if parsed.Image != nil {
			feedIconURL = parsed.Image.URL
		}
		data, mime := f.FetchFavicon(ctx, effectiveSite, feed.FeedURL, feedIconURL)
		if mime == "" {
			mime = "none"
		}
		_ = db.SetFeedIcon(feed.ID, data, mime)
	}

	limit := len(parsed.Items)
	if limit > 100 {
		limit = 100
	}
	posts := make([]Post, 0, limit)
	for _, item := range parsed.Items[:limit] {
		posts = append(posts, parseFeedItem(item, effectiveSite))
	}
	return db.indexFeed(feed.ID, posts)
}

func parseFeedItem(item *gofeed.Item, feedSiteURL string) Post {
	link := strings.TrimSpace(item.Link)
	if link != "" && feedSiteURL != "" && !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "https://") {
		if base, err := url.Parse(feedSiteURL); err == nil {
			if u, err := base.Parse(link); err == nil {
				link = u.String()
			}
		}
	}

	guid := firstNonEmpty(item.GUID, link)
	if guid == "" {
		sum := sha256.Sum256([]byte(item.Title + ":" + item.Published))
		guid = hex.EncodeToString(sum[:])
	}

	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "(Untitled)"
	}

	author := ""
	if item.Author != nil {
		author = strings.TrimSpace(item.Author.Name)
	} else if len(item.Authors) > 0 && item.Authors[0] != nil {
		author = strings.TrimSpace(item.Authors[0].Name)
	}

	var pubAt *string
	if item.PublishedParsed != nil {
		s := item.PublishedParsed.UTC().Format("2006-01-02T15:04:05Z")
		pubAt = &s
	} else if item.UpdatedParsed != nil {
		s := item.UpdatedParsed.UTC().Format("2006-01-02T15:04:05Z")
		pubAt = &s
	}

	rawHTML := item.Content
	if rawHTML == "" {
		rawHTML = item.Description
	}
	if rawHTML == "" {
		// YouTube Atom feeds put episode descriptions in media:group -> media:description
		if mg, ok := item.Extensions["media"]["group"]; ok && len(mg) > 0 {
			if descs, ok := mg[0].Children["description"]; ok && len(descs) > 0 {
				rawHTML = descs[0].Value
			}
		}
	}

	baseURL := firstNonEmpty(link, feedSiteURL)
	cleanHTML := SanitizeHTML(rawHTML, baseURL)
	summary, wc := ExtractTextStats(cleanHTML)
	audioURL, audioMime, audioDur := extractAudioFromItem(item, link)

	tags := NormalizeTags(item.Categories)
	if len(tags) > 15 {
		tags = tags[:15]
	}

	return Post{
		GUID:          guid,
		Title:         title,
		URL:           link,
		Author:        author,
		PublishedAt:   pubAt,
		Summary:       summary,
		ContentHTML:   cleanHTML,
		WordCount:     wc,
		Tags:          tags,
		AudioURL:      audioURL,
		AudioMime:     audioMime,
		AudioDuration: audioDur,
	}
}

func extractAudioFromItem(item *gofeed.Item, link string) (string, string, int) {
	dur := 0
	if item.ITunesExt != nil && item.ITunesExt.Duration != "" {
		dur = ParseDurationSeconds(item.ITunesExt.Duration)
	}
	for _, enc := range item.Enclosures {
		href := strings.TrimSpace(enc.URL)
		mime := strings.ToLower(strings.Split(enc.Type, ";")[0])
		if href == "" {
			continue
		}
		if strings.HasPrefix(mime, "audio/") || hasAudioExt(href) {
			if mime == "" {
				mime = "audio/mpeg"
			}
			return href, mime, dur
		}
	}
	if ytExts, ok := item.Extensions["yt"]["videoId"]; ok && len(ytExts) > 0 && ytExts[0].Value != "" {
		return "https://www.youtube.com/watch?v=" + strings.TrimSpace(ytExts[0].Value), "audio/youtube", dur
	}
	if link != "" && ytVideoRe.MatchString(link) {
		return link, "audio/youtube", dur
	}
	return "", "", 0
}

func ParseDurationSeconds(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	parts := strings.Split(s, ":")
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return 0
		}
		nums[i] = n
	}
	if len(nums) == 2 {
		return nums[0]*60 + nums[1]
	}
	if len(nums) == 3 {
		return nums[0]*3600 + nums[1]*60 + nums[2]
	}
	return 0
}

func hasAudioExt(rawURL string) bool {
	lower := strings.ToLower(strings.Split(rawURL, "?")[0])
	for _, ext := range audioExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// RefreshFeeds concurrently refreshes all (or selected) feeds using a bounded worker pool.
func (f *Fetcher) RefreshFeeds(ctx context.Context, db *DB, machine *RefreshMachine, feedIDs []int64, onDone func()) {
	start := time.Now()
	operation := "pool_refresh"
	if len(feedIDs) > 0 {
		operation = "pool_partial"
	}
	feeds, err := db.ListFeeds()
	if err != nil {
		db.poolMetrics.observe(operation, start, true, 0)
		return
	}
	if len(feedIDs) > 0 {
		idSet := map[int64]bool{}
		for _, id := range feedIDs {
			idSet[id] = true
		}
		filtered := make([]Feed, 0, len(feedIDs))
		for _, fd := range feeds {
			if idSet[fd.ID] {
				filtered = append(filtered, fd)
			}
		}
		feeds = filtered
	}

	if !machine.Start(len(feeds)) {
		return
	}

	go func() {
		defer func() {
			if len(feeds) > 0 {
				db.poolMetrics.observe(operation, start, machine.Snapshot().Errors > 0, 0)
			}
			machine.Finish(UTCNowISO())
			if onDone != nil {
				onDone()
			}
		}()
		sem := make(chan struct{}, 10)
		var wg sync.WaitGroup
		for _, feed := range feeds {
			wg.Add(1)
			go func(fd Feed) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				_, fetchErr := f.FetchSingleFeed(ctx, db, fd)
				machine.RecordProgress(fetchErr != nil)
			}(feed)
		}
		wg.Wait()
	}()
}

// -----------------------------------------------------------------------------
// Favicon discovery & caching
// -----------------------------------------------------------------------------

func (f *Fetcher) FetchFavicon(ctx context.Context, siteURL, feedURL, feedIconURL string) ([]byte, string) {
	originSrc := firstNonEmpty(siteURL, feedURL)
	var origin string
	if u, err := url.Parse(originSrc); err == nil && u.Scheme != "" && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
	}

	if feedIconURL != "" {
		target := resolveURL(originSrc, feedIconURL)
		if data, mime := f.tryDownloadIcon(ctx, target); len(data) > 0 {
			return data, mime
		}
	}

	var candidates []string
	if origin != "" {
		pageURL := origin
		if strings.HasPrefix(siteURL, "http://") || strings.HasPrefix(siteURL, "https://") {
			pageURL = siteURL
		}
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil); err == nil {
			req.Header.Set("User-Agent", UserAgent)
			if resp, err := f.Client.Do(req); err == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 150_000))
				resp.Body.Close()
				if resp.StatusCode < 400 && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
					candidates = append(candidates, findIconLinksInHTML(body, resp.Request.URL.String())...)
				}
			}
		}
		candidates = append(candidates, origin+"/favicon.ico")
	}

	seen := map[string]bool{}
	for _, c := range candidates {
		if seen[c] {
			continue
		}
		seen[c] = true
		if data, mime := f.tryDownloadIcon(ctx, c); len(data) > 0 {
			return data, mime
		}
	}
	return nil, ""
}

func (f *Fetcher) tryDownloadIcon(ctx context.Context, target string) ([]byte, string) {
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		return nil, ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, ""
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIconBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxIconBytes {
		return nil, ""
	}
	mime := sniffImageMime(data, resp.Header.Get("Content-Type"))
	if mime == "" {
		return nil, ""
	}
	return data, mime
}

func sniffImageMime(data []byte, headerMime string) string {
	switch {
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case bytes.HasPrefix(data, []byte{0, 0, 1, 0}) || bytes.HasPrefix(data, []byte{0, 0, 2, 0}):
		return "image/x-icon"
	case bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	}
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	lower := bytes.ToLower(bytes.TrimSpace(head))
	if bytes.Contains(lower, []byte("<svg")) {
		return "image/svg+xml"
	}
	mime := strings.ToLower(strings.TrimSpace(strings.Split(headerMime, ";")[0]))
	if strings.HasPrefix(mime, "image/") && !bytes.Contains(lower, []byte("<html")) && !bytes.Contains(lower, []byte("<!doctype")) {
		return mime
	}
	return ""
}

func findIconLinksInHTML(body []byte, baseURL string) []string {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "link" {
			rel := strings.ToLower(getAttr(n, "rel"))
			href := strings.TrimSpace(getAttr(n, "href"))
			if strings.Contains(rel, "icon") && !strings.Contains(rel, "mask-icon") && href != "" && !strings.HasPrefix(href, "data:") {
				out = append(out, resolveURL(baseURL, href))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// -----------------------------------------------------------------------------
// Full-Article Readability Extractor (for summary-only / Discovery feeds)
// -----------------------------------------------------------------------------

func (f *Fetcher) FetchFullArticle(ctx context.Context, rawURL string) (cleanHTML, summary string, wordCount int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := f.Client.Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		return "", "", 0, fmt.Errorf("URL did not return HTML")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", 0, err
	}
	cleanHTML, summary, wordCount = ExtractArticleHTML(string(body), resp.Request.URL.String())
	return cleanHTML, summary, wordCount, nil
}

func ExtractArticleHTML(pageHTML, baseURL string) (string, string, int) {
	doc, err := html.Parse(strings.NewReader(pageHTML))
	if err != nil {
		return "", "", 0
	}

	stripTags := map[string]bool{
		"script": true, "style": true, "nav": true, "header": true, "footer": true,
		"aside": true, "menu": true, "dialog": true, "noscript": true, "form": true, "iframe": true,
	}
	var strip func(*html.Node)
	strip = func(n *html.Node) {
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			if c.Type == html.ElementNode && stripTags[c.Data] {
				n.RemoveChild(c)
			} else {
				strip(c)
			}
			c = next
		}
	}
	strip(doc)

	var bestArticle, bestMain, bestDiv, bodyNode *html.Node
	bestArtLen, bestMainLen, bestDivScore := 0, 0, 0

	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "body":
				bodyNode = n
			case "article":
				if l := nodeTextLen(n); l > bestArtLen {
					bestArtLen = l
					bestArticle = n
				}
			case "main":
				if l := nodeTextLen(n); l > bestMainLen {
					bestMainLen = l
					bestMain = n
				}
			case "div", "section":
				clsID := getAttr(n, "class") + " " + getAttr(n, "id")
				if !boilerplateRe.MatchString(clsID) {
					score := directParagraphTextLen(n)
					if score > bestDivScore {
						bestDivScore = score
						bestDiv = n
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)

	candidate := bodyNode
	if bestArticle != nil && bestArtLen >= 200 {
		candidate = bestArticle
	} else if bestMain != nil && bestMainLen >= 200 {
		candidate = bestMain
	} else if bestDiv != nil && bestDivScore >= 150 {
		candidate = bestDiv
	}
	if candidate == nil {
		candidate = doc
	}

	var buf bytes.Buffer
	_ = html.Render(&buf, candidate)
	clean := SanitizeHTML(buf.String(), baseURL)
	summary, wc := ExtractTextStats(clean)
	return clean, summary, wc
}

func nodeTextLen(n *html.Node) int {
	total := 0
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			total += len(strings.TrimSpace(cur.Data))
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return total
}

func directParagraphTextLen(n *html.Node) int {
	total := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "p" {
			total += nodeTextLen(c)
		}
	}
	return total
}

func resolveURL(baseStr, ref string) string {
	b, err := url.Parse(baseStr)
	if err != nil {
		return ref
	}
	u, err := b.Parse(ref)
	if err != nil {
		return ref
	}
	return u.String()
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if strings.EqualFold(n.Attr[i].Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func delAttr(n *html.Node, key string) {
	out := n.Attr[:0]
	for _, a := range n.Attr {
		if !strings.EqualFold(a.Key, key) {
			out = append(out, a)
		}
	}
	n.Attr = out
}

func truncateErr(s string) string {
	if len(s) > 240 {
		return s[:240]
	}
	return s
}
