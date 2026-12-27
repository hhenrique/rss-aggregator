// Package dedup derives comparison keys from items and decides whether two
// items are the same article.
package dedup

import (
	"net/url"
	"strings"
	"time"
	"unicode"
)

// TitleWindow is how far apart two same-titled items may be published and
// still count as the same article.
const TitleWindow = 72 * time.Hour

const (
	minTitleWords    = 4
	minCJKTitleRunes = 10
	maxSuffixWords   = 4
)

// Keys are the normalized values two items are compared by. An empty key means
// "too weak to compare" and never matches anything.
type Keys struct {
	FeedID    int64
	Published time.Time
	URL       string
	Title     string
	// TitleShort is Title without a trailing " - Site Name"-like segment.
	TitleShort string
}

// Same reports whether a and b are the same article.
//
// Within one feed, the publisher gave the items distinct IDs, so both link and
// title must agree: changelog-like feeds often point every item at one page.
// Across feeds, either the link or the title is enough.
func Same(a, b Keys) bool {
	urlMatch := a.URL != "" && a.URL == b.URL
	titleMatch := sameTitle(a, b) && a.Published.Sub(b.Published).Abs() <= TitleWindow
	if a.FeedID == b.FeedID {
		return urlMatch && titleMatch
	}
	return urlMatch || titleMatch
}

// sameTitle deliberately does not match short against short: "X review -
// camera" and "X review - battery" are different articles.
func sameTitle(a, b Keys) bool {
	if a.Title != "" && (a.Title == b.Title || a.Title == b.TitleShort) {
		return true
	}
	return a.TitleShort != "" && a.TitleShort == b.Title
}

var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "dclid": true, "msclkid": true, "yclid": true,
	"igshid": true, "mc_cid": true, "mc_eid": true, "_ga": true, "ncid": true,
	"smid": true, "cmpid": true, "ftag": true, "ref_src": true,
	"at_medium": true, "at_campaign": true, "at_format": true,
}

func isTracking(key string, values []string) bool {
	key = strings.ToLower(key)
	if strings.HasPrefix(key, "utm_") || trackingParams[key] {
		return true
	}
	// ref/source can be meaningful (e.g. a git ref), so judge by value.
	if key == "ref" || key == "source" || key == "src" || key == "from" {
		v := strings.ToLower(strings.Join(values, ""))
		return v == "rss" || v == "feed" || v == "rssfeed" || v == "atom"
	}
	return false
}

// URLKey normalizes a link for comparison. The result is not a usable URL.
// It is empty for unusable links and bare homepages.
func URLKey(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "m.")
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		host += ":" + p
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimSuffix(path, "/amp")

	q := u.Query()
	for k, v := range q {
		if isTracking(k, v) {
			q.Del(k)
		}
	}
	query := q.Encode() // sorted by key
	if path == "" && query == "" {
		return ""
	}
	if query != "" {
		query = "?" + query
	}
	return host + path + query
}

// TitleKeys returns the full title key and, if the title ends in a short
// segment such as " | Reuters", the key without it. A segment naming the feed
// itself is always dropped.
func TitleKeys(title, feedTitle string) (full, short string) {
	head, tail, ok := cutSuffix(title)
	if ok && normalize(tail) != "" && normalize(tail) == normalize(feedTitle) {
		return key(head), ""
	}
	full = key(title)
	if ok && len(strings.Fields(tail)) <= maxSuffixWords {
		short = key(head)
	}
	return full, short
}

func cutSuffix(title string) (head, tail string, ok bool) {
	best, size := -1, 0
	for _, sep := range []string{" | ", " - ", " – ", " — ", " · "} {
		if i := strings.LastIndex(title, sep); i > best {
			best, size = i, len(sep)
		}
	}
	if best < 0 {
		return title, "", false
	}
	return title[:best], title[best+size:], true
}

func key(title string) string {
	n := normalize(title)
	if len(strings.Fields(n)) >= minTitleWords {
		return n
	}
	// CJK titles have no spaces to count words by.
	if strings.ContainsFunc(n, isCJK) && len([]rune(n)) >= minCJKTitleRunes {
		return n
	}
	return ""
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// normalize lowercases, drops apostrophes, and turns other punctuation into
// single spaces.
func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r):
			b.WriteRune(r)
		case r == '\'' || r == '’' || r == '‘':
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
