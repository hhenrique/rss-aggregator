// Package fetch downloads and parses feeds, and polls them on a schedule.
package fetch

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"

	"rss-aggregator/internal/store"
)

const (
	// Some sites, such as cbc.ca, drop connections from any client with
	// "aggregator" in its name.
	userAgent  = "rss-reader/1.0"
	maxBody    = 20 << 20
	workers    = 8
	maxBackoff = 24 * time.Hour
)

var client = &http.Client{Timeout: 30 * time.Second}

type statusError struct {
	status     string
	retryAfter time.Duration
}

func (e *statusError) Error() string { return "the server answered " + e.status }

type response struct {
	notModified  bool
	body         []byte
	url          *url.URL // after redirects
	etag         string
	lastModified string
}

func get(ctx context.Context, rawURL, etag, lastModified string) (*response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/atom+xml, application/rss+xml, application/feed+json, application/xml;q=0.9, text/html;q=0.8, */*;q=0.5")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified {
		return &response{notModified: true}, nil
	}
	if res.StatusCode != http.StatusOK {
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return nil, &statusError{res.Status, time.Duration(max(seconds, 0)) * time.Second}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("the response is larger than %d MB", maxBody>>20)
	}
	return &response{
		body: body, url: res.Request.URL,
		etag: res.Header.Get("ETag"), lastModified: res.Header.Get("Last-Modified"),
	}, nil
}

// Discover turns what the user typed, a feed or a web page that links to one,
// into a feed URL and title.
func Discover(ctx context.Context, input string) (feedURL, title string, err error) {
	input = strings.TrimSpace(input)
	if !strings.Contains(input, "://") {
		input = "https://" + input
	}
	u, err := url.Parse(input)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", errors.New("that is not a web address")
	}
	res, err := get(ctx, input, "", "")
	if err != nil {
		return "", "", err
	}
	if feed, err := gofeed.NewParser().Parse(bytes.NewReader(res.body)); err == nil {
		return input, strings.TrimSpace(feed.Title), nil
	}
	link := feedLink(res.body, res.url)
	if link == "" {
		return "", "", errors.New("that page does not link to a feed, so paste the address of the feed itself")
	}
	if res, err = get(ctx, link, "", ""); err != nil {
		return "", "", err
	}
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(res.body))
	if err != nil {
		return "", "", fmt.Errorf("the page links to %s, which is not a valid feed: %w", link, err)
	}
	return link, strings.TrimSpace(feed.Title), nil
}

// feedLink returns the first feed advertised by an HTML page, or "".
func feedLink(page []byte, base *url.URL) string {
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			if t.Data != "link" {
				continue
			}
			attr := map[string]string{}
			for _, a := range t.Attr {
				attr[a.Key] = a.Val
			}
			isFeed := slices.Contains([]string{"application/rss+xml", "application/atom+xml", "application/feed+json"},
				strings.ToLower(attr["type"]))
			if !isFeed || !slices.Contains(strings.Fields(strings.ToLower(attr["rel"])), "alternate") {
				continue
			}
			if u, err := base.Parse(attr["href"]); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				return u.String()
			}
		}
	}
}

func parse(res *response) (store.Fetched, error) {
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(res.body))
	if err != nil {
		return store.Fetched{}, err
	}
	out := store.Fetched{
		Title: strings.TrimSpace(feed.Title), SiteURL: feed.Link,
		ETag: res.etag, LastModified: res.lastModified,
	}
	for _, it := range feed.Items {
		link := it.Link
		// FeedBurner replaces links with redirects but keeps the original.
		if ext := it.Extensions["feedburner"]["origLink"]; len(ext) > 0 && ext[0].Value != "" {
			link = ext[0].Value
		}
		if u, err := res.url.Parse(strings.TrimSpace(link)); err == nil && link != "" {
			link = u.String()
		}
		item := store.Item{
			GUID:       cmp.Or(strings.TrimSpace(it.GUID), link, it.Title),
			URL:        link,
			Title:      strings.TrimSpace(it.Title),
			Content:    cmp.Or(it.Content, it.Description),
			Categories: it.Categories,
		}
		if item.GUID == "" {
			continue
		}
		var authors []string
		for _, a := range it.Authors {
			if a != nil {
				authors = append(authors, cmp.Or(a.Name, a.Email))
			}
		}
		item.Author = strings.Join(authors, ", ")
		if it.UpdatedParsed != nil {
			item.Updated = *it.UpdatedParsed
		}
		if it.PublishedParsed != nil {
			item.Published = *it.PublishedParsed
		} else {
			item.Published = item.Updated
		}
		out.Items = append(out.Items, item)
	}
	slices.SortStableFunc(out.Items, func(a, b store.Item) int { return a.Published.Compare(b.Published) })
	return out, nil
}

// Poller fetches feeds when they are due. It is the only thing that saves
// fetched items, so a feed is never fetched twice at once.
type Poller struct {
	store     *store.Store
	interval  time.Duration
	retention time.Duration
	wake      chan struct{}
	requests  chan chan struct{}
}

func NewPoller(s *store.Store, interval, retention time.Duration) *Poller {
	return &Poller{store: s, interval: interval, retention: retention, wake: make(chan struct{}, 1), requests: make(chan chan struct{})}
}

// Wake makes the poller look for due feeds now. It never blocks.
func (p *Poller) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Check fetches due feeds and waits until their stories can be read, or until
// ctx is done.
func (p *Poller) Check(ctx context.Context) error {
	done := make(chan struct{})
	select {
	case p.requests <- done: // blocks while the poller is busy
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run polls until ctx is canceled.
func (p *Poller) Run(ctx context.Context) {
	tick := time.Tick(time.Minute)
	for {
		p.update(ctx)
		p.updateIcons(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick:
		case <-p.wake:
		case done := <-p.requests:
			p.update(ctx)
			close(done)
		}
	}
}

func (p *Poller) update(ctx context.Context) {
	p.Poll(ctx)
	// Rule changes also bring up items to group, so do not wait for a fetch.
	if err := p.store.GroupStories(ctx, time.Now()); err != nil && ctx.Err() == nil {
		slog.Error("grouping stories", "error", err)
	}
}

// Poll fetches all due feeds and waits for them to finish.
func (p *Poller) Poll(ctx context.Context) {
	feeds, err := p.store.DueFeeds(ctx, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("listing due feeds", "error", err)
		}
		return
	}
	if len(feeds) == 0 {
		return
	}
	queue := make(chan store.Feed)
	var wg sync.WaitGroup
	for range min(workers, len(feeds)) {
		wg.Go(func() {
			for f := range queue {
				if err := p.fetch(ctx, f); err != nil && ctx.Err() == nil {
					slog.Error("saving feed", "url", f.URL, "error", err)
				}
			}
		})
	}
	for _, f := range feeds {
		queue <- f
	}
	close(queue)
	wg.Wait()
	if err := p.store.Prune(ctx, time.Now().Add(-p.retention)); err != nil && ctx.Err() == nil {
		slog.Error("pruning old items", "error", err)
	}
}

func (p *Poller) fetch(ctx context.Context, f store.Feed) error {
	res, err := get(ctx, f.URL, f.ETag, f.LastModified)
	now := time.Now()
	next := now.Add(p.interval)
	if err == nil && res.notModified {
		return p.store.SaveUnchanged(ctx, f.ID, now, next)
	}
	var fetched store.Fetched
	if err == nil {
		fetched, err = parse(res)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil // shutting down: not the feed's fault
		}
		slog.Warn("fetching feed", "url", f.URL, "error", err)
		return p.store.SaveError(ctx, f.ID, err.Error(), now.Add(p.backoff(f.ErrorCount, err)))
	}
	return p.store.SaveFetched(ctx, f.ID, fetched, now, next)
}

// backoff doubles the interval per consecutive failure, honoring Retry-After.
func (p *Poller) backoff(failures int, err error) time.Duration {
	d := min(p.interval<<min(failures, 6), maxBackoff)
	if se, ok := errors.AsType[*statusError](err); ok {
		d = max(d, min(se.retryAfter, maxBackoff))
	}
	return d
}
