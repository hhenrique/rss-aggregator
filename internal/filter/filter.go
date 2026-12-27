// Package filter decides which items to hide, based on user-defined rules.
package filter

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

const (
	Block = "block" // hide items that match
	Only  = "only"  // hide items that match none of the "only" rules
)

var (
	Actions = []string{Block, Only}
	Fields  = []string{"topic", "title", "content", "author", "category", "url", "any"}
	Kinds   = []string{"words", "regex"}
)

// Rule is one user-defined filter. FeedID 0 applies it to every feed.
type Rule struct {
	ID        int64
	FeedID    int64
	FeedTitle string // display only
	Action    string
	Field     string
	Kind      string
	Pattern   string
}

// Item is the part of a feed item that rules can look at.
type Item struct {
	FeedID     int64
	Title      string
	Content    string // HTML
	Author     string
	URL        string
	Categories []string
}

type compiled struct {
	Rule
	re *regexp.Regexp
}

// Set is a compiled list of rules.
type Set struct{ rules []compiled }

// Compile validates and compiles rules.
func Compile(rules []Rule) (*Set, error) {
	s := &Set{}
	for _, r := range rules {
		re, err := compile(r)
		if err != nil {
			return nil, err
		}
		s.rules = append(s.rules, compiled{r, re})
	}
	return s, nil
}

func compile(r Rule) (*regexp.Regexp, error) {
	if !slices.Contains(Actions, r.Action) || !slices.Contains(Fields, r.Field) || !slices.Contains(Kinds, r.Kind) {
		return nil, errors.New("unknown rule action, field or kind")
	}
	if strings.TrimSpace(r.Pattern) == "" {
		return nil, errors.New("the pattern is empty")
	}
	if r.Kind == "regex" {
		return regexp.Compile("(?i)" + r.Pattern)
	}
	var words []string
	for w := range strings.SplitSeq(r.Pattern, ",") {
		if w = strings.TrimSpace(w); w != "" {
			words = append(words, regexp.QuoteMeta(w))
		}
	}
	if len(words) == 0 {
		return nil, errors.New("the pattern has no words")
	}
	// \b is ASCII-only in Go, so spell out Unicode word boundaries.
	return regexp.Compile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + strings.Join(words, "|") + `)(?:$|[^\p{L}\p{N}])`)
}

// Check returns why the item should be hidden, or "" to keep it. Block rules
// win over "only" rules.
func (s *Set) Check(it Item) string {
	text := "" // stripped lazily: most rules never look at the content
	stripped := false
	// match returns the text that matched.
	match := func(c compiled) (string, bool) {
		if (c.Field == "content" || c.Field == "any") && !stripped {
			text, stripped = StripHTML(it.Content), true
		}
		for _, v := range values(c.Field, it, text) {
			if loc := c.re.FindStringIndex(v); loc != nil {
				return strings.TrimFunc(v[loc[0]:loc[1]], func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), true
			}
		}
		return "", false
	}

	hasOnly, onlyMatched := false, false
	for _, c := range s.rules {
		if c.FeedID != 0 && c.FeedID != it.FeedID {
			continue
		}
		switch c.Action {
		case Block:
			if found, ok := match(c); ok {
				return fmt.Sprintf("Hidden by %s: “%s”", c.Field, found)
			}
		case Only:
			hasOnly = true
			if !onlyMatched {
				_, onlyMatched = match(c)
			}
		}
	}
	if hasOnly && !onlyMatched {
		return "Hidden because it matches no “show only” rule"
	}
	return ""
}

func values(field string, it Item, text string) []string {
	switch field {
	case "title":
		return []string{it.Title}
	case "content":
		return []string{text}
	case "author":
		return []string{it.Author}
	case "category":
		return it.Categories
	case "url":
		return []string{it.URL}
	case "topic":
		return append(slices.Clone(it.Categories), sections(it.URL))
	default: // any
		return append(slices.Clone(it.Categories), it.Title, text, it.Author, it.URL)
	}
}

// sections returns the host and directory part of a URL. The last path segment
// is left out because it is usually a headline, not a topic.
func sections(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	return u.Hostname() + path[:strings.LastIndex(path, "/")+1]
}

// StripHTML returns the text of an HTML fragment.
func StripHTML(s string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return b.String()
		case html.TextToken:
			b.Write(z.Text())
			b.WriteByte(' ')
		}
	}
}
