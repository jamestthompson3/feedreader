package reader

import (
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"

	"golang.org/x/net/html"
)

type OpmlFeed struct {
	FeedURL     string
	Title       string
	SiteURL     string
	Description string
	Folder      string
}

// ParseImportFile parses either an OPML XML file or a Substack subscriptions CSV export.
func ParseImportFile(raw []byte, filename string) []OpmlFeed {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil
	}

	lowerName := strings.ToLower(filename)
	if strings.HasSuffix(lowerName, ".csv") || (!bytes.HasPrefix(trimmed, []byte("<")) && bytes.Contains(trimmed, []byte(","))) {
		if feeds := parseSubstackCSV(trimmed); len(feeds) > 0 {
			return dedupeOpmlFeeds(feeds)
		}
	}

	feeds, err := parseOpmlXML(trimmed)
	if err != nil || len(feeds) == 0 {
		feeds = parseOpmlLenient(trimmed)
	}
	return dedupeOpmlFeeds(feeds)
}

type xmlOutline struct {
	Attrs    []xml.Attr   `xml:",any,attr"`
	Children []xmlOutline `xml:"outline"`
}

type xmlOPML struct {
	Body struct {
		Outlines []xmlOutline `xml:"outline"`
	} `xml:"body"`
}

func parseOpmlXML(raw []byte) ([]OpmlFeed, error) {
	var doc xmlOPML
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var out []OpmlFeed
	walkXMLOutlines(doc.Body.Outlines, "", &out)
	return out, nil
}

func walkXMLOutlines(nodes []xmlOutline, folder string, out *[]OpmlFeed) {
	for _, n := range nodes {
		attrs := map[string]string{}
		for _, a := range n.Attrs {
			attrs[strings.ToLower(a.Name.Local)] = strings.TrimSpace(a.Value)
		}
		xmlURL := firstNonEmpty(attrs["xmlurl"], attrs["url"])
		title := firstNonEmpty(attrs["title"], attrs["text"])
		htmlURL := attrs["htmlurl"]
		desc := attrs["description"]

		if xmlURL != "" {
			*out = append(*out, OpmlFeed{
				FeedURL:     xmlURL,
				Title:       firstNonEmpty(title, xmlURL),
				SiteURL:     htmlURL,
				Description: desc,
				Folder:      folder,
			})
			if len(n.Children) > 0 {
				walkXMLOutlines(n.Children, folder, out)
			}
		} else {
			nextFolder := title
			if folder != "" && title != "" {
				nextFolder = folder + " / " + title
			} else if title == "" {
				nextFolder = folder
			}
			walkXMLOutlines(n.Children, nextFolder, out)
		}
	}
}

func parseOpmlLenient(raw []byte) []OpmlFeed {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	var out []OpmlFeed
	var walk func(n *html.Node, folder string)
	walk = func(n *html.Node, folder string) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "outline") {
			attrs := map[string]string{}
			for _, a := range n.Attr {
				attrs[strings.ToLower(a.Key)] = strings.TrimSpace(a.Val)
			}
			xmlURL := firstNonEmpty(attrs["xmlurl"], attrs["url"])
			title := firstNonEmpty(attrs["title"], attrs["text"])
			if xmlURL != "" {
				out = append(out, OpmlFeed{
					FeedURL:     xmlURL,
					Title:       firstNonEmpty(title, xmlURL),
					SiteURL:     attrs["htmlurl"],
					Description: attrs["description"],
					Folder:      folder,
				})
			} else if title != "" {
				if folder != "" {
					folder = folder + " / " + title
				} else {
					folder = title
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, folder)
		}
	}
	walk(doc, "")
	return out
}

// parseSubstackCSV imports Substack's "Settings -> Exports -> Subscriptions" CSV.
func parseSubstackCSV(raw []byte) []OpmlFeed {
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil || len(header) == 0 {
		return nil
	}

	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	urlCol := firstIndex(colIdx, "url", "publication_url", "site_url", "subdomain", "feed_url")
	nameCol := firstIndex(colIdx, "name", "title", "publication_name", "publication")
	if urlCol < 0 {
		return nil
	}

	var out []OpmlFeed
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil || urlCol >= len(rec) {
			continue
		}
		rawURL := strings.TrimSpace(rec[urlCol])
		if rawURL == "" {
			continue
		}
		// Handle bare Substack subdomains like "dynomight"
		if !strings.Contains(rawURL, ".") && !strings.HasPrefix(rawURL, "http") {
			rawURL = "https://" + rawURL + ".substack.com"
		} else if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
			rawURL = "https://" + rawURL
		}
		siteURL := strings.TrimRight(rawURL, "/")
		feedURL := siteURL
		if !strings.HasSuffix(strings.ToLower(feedURL), "/feed") && !strings.HasSuffix(strings.ToLower(feedURL), ".xml") {
			feedURL = siteURL + "/feed"
		}
		title := siteURL
		if nameCol >= 0 && nameCol < len(rec) && strings.TrimSpace(rec[nameCol]) != "" {
			title = strings.TrimSpace(rec[nameCol])
		}
		out = append(out, OpmlFeed{
			FeedURL: feedURL,
			Title:   title,
			SiteURL: siteURL,
			Folder:  "Substack",
		})
	}
	return out
}

func ExportOPML(feeds []Feed) string {
	byFolder := map[string][]Feed{}
	for _, f := range feeds {
		byFolder[f.Folder] = append(byFolder[f.Folder], f)
	}
	folders := make([]string, 0, len(byFolder))
	for k := range byFolder {
		folders = append(folders, k)
	}
	sort.Strings(folders)

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<opml version=\"2.0\">\n")
	b.WriteString("  <head><title>Calm Reader Subscriptions</title></head>\n")
	b.WriteString("  <body>\n")

	for _, folder := range folders {
		items := byFolder[folder]
		sort.Slice(items, func(i, j int) bool {
			return strings.ToLower(items[i].Title) < strings.ToLower(items[j].Title)
		})
		indent := "    "
		if folder != "" {
			esc := xmlAttrEscape(folder)
			b.WriteString(fmt.Sprintf("    <outline text=\"%s\" title=\"%s\">\n", esc, esc))
			indent = "      "
		}
		for _, f := range items {
			b.WriteString(fmt.Sprintf(
				"%s<outline type=\"rss\" text=\"%s\" title=\"%s\" xmlUrl=\"%s\" htmlUrl=\"%s\"/>\n",
				indent,
				xmlAttrEscape(f.Title),
				xmlAttrEscape(f.Title),
				xmlAttrEscape(f.FeedURL),
				xmlAttrEscape(f.SiteURL),
			))
		}
		if folder != "" {
			b.WriteString("    </outline>\n")
		}
	}
	b.WriteString("  </body>\n</opml>\n")
	return b.String()
}

func dedupeOpmlFeeds(feeds []OpmlFeed) []OpmlFeed {
	seen := map[string]bool{}
	out := make([]OpmlFeed, 0, len(feeds))
	for _, f := range feeds {
		if f.FeedURL == "" || seen[f.FeedURL] {
			continue
		}
		seen[f.FeedURL] = true
		out = append(out, f)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstIndex(m map[string]int, keys ...string) int {
	for _, k := range keys {
		if idx, ok := m[k]; ok {
			return idx
		}
	}
	return -1
}

func xmlAttrEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
