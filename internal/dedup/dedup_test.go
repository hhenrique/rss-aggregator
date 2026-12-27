package dedup

import (
	"testing"
	"time"
)

func TestURLKey(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.Example.com/a/?utm_source=rss&fbclid=1#top": "example.com/a",
		"http://example.com/a":                   "example.com/a",
		"https://example.com/a?b=2&a=1":          "example.com/a?a=1&b=2",
		"https://example.com/a?ref=rss":          "example.com/a",
		"https://example.com/a?ref=main":         "example.com/a?ref=main",
		"https://example.com/story/amp/":         "example.com/story",
		"https://news.ycombinator.com/item?id=1": "news.ycombinator.com/item?id=1",
		"https://example.com/":                   "",
		"not a link":                             "",
	} {
		if got := URLKey(in); got != want {
			t.Errorf("URLKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSame(t *testing.T) {
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	mk := func(feed int64, link, title string, at time.Time) Keys {
		full, short := TitleKeys(title, "Some Feed")
		return Keys{feed, at, URLKey(link), full, short}
	}
	base := mk(1, "https://a.com/1", "Parliament passes the new budget", now)
	tests := []struct {
		name string
		a, b Keys
		want bool
	}{
		{"same link", base, mk(2, "https://www.a.com/1?utm_medium=x", "Other", now), true},
		{"same title", base, mk(2, "https://b.com/9", "Parliament Passes the New Budget!", now.Add(time.Hour)), true},
		{"site suffix", base, mk(2, "https://b.com/9", "Parliament passes the new budget - Reuters", now), true},
		{"title too far apart", base, mk(2, "https://b.com/9", "Parliament passes the new budget", now.Add(-96*time.Hour)), false},
		{"different numbers", mk(1, "https://a.com/2", "Daily briefing for December 26", now), mk(2, "https://b.com/2", "Daily briefing for December 27", now), false},
		{"different suffixes", mk(1, "https://a.com/2", "New flagship phone review - camera", now), mk(2, "https://b.com/2", "New flagship phone review - battery", now), false},
		{"short titles", mk(1, "https://a.com/2", "Weekly links", now), mk(2, "https://b.com/2", "Weekly links", now), false},
		{"one feed, shared link", mk(1, "https://a.com/changes", "Version 2 is out now", now), mk(1, "https://a.com/changes", "Version 3 is out now", now), false},
		{"one feed, reposted", base, mk(1, "https://a.com/1", "Parliament passes the new budget", now), true},
	}
	for _, tt := range tests {
		if Same(tt.a, tt.b) != tt.want || Same(tt.b, tt.a) != tt.want {
			t.Errorf("%s: want %v both ways", tt.name, tt.want)
		}
	}
}
