package fetch

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"

	"rss-aggregator/internal/store"
)

const (
	maxIcon      = 512 << 10
	maxIconPage  = 2 << 20
	iconTTL      = 30 * 24 * time.Hour
	iconRetry    = 24 * time.Hour
	iconAttempts = 4
)

// publicClient only connects to public addresses: feeds choose what it fetches,
// and must not be able to point it at services on the local network.
var publicClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, Control: publicOnly}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	},
}

func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if ip := ap.Addr().Unmap(); !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return fmt.Errorf("%s is not a public address", ip)
	}
	return nil
}

func getLimited(ctx context.Context, rawURL string, limit int64) ([]byte, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := publicClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, nil, &statusError{status: res.Status}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	return body, res.Request.URL, err
}

// fetchIcon finds the icon of the site a feed belongs to.
func fetchIcon(ctx context.Context, f store.Feed) (icon []byte, contentType string, err error) {
	var candidates []string
	for _, site := range []string{f.SiteURL, f.URL} {
		u, err := url.Parse(site)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		if site == f.SiteURL {
			// An unreadable page is fine: there is still /favicon.ico.
			if page, base, err := getLimited(ctx, site, maxIconPage); err == nil {
				candidates = append(candidates, iconLinks(page, base)...)
			}
		}
		candidates = append(candidates, u.Scheme+"://"+u.Host+"/favicon.ico")
	}
	err = errors.New("the site has no icon")
	for _, c := range candidates[:min(len(candidates), iconAttempts)] {
		body, _, getErr := getLimited(ctx, c, maxIcon+1)
		if getErr != nil {
			err = getErr
			continue
		}
		// Go by the content, not by what the server claims. SVG is left out: it
		// can contain scripts.
		switch t := http.DetectContentType(body); t {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "image/x-icon":
			if len(body) <= maxIcon {
				return body, t, nil
			}
		}
	}
	return nil, "", err
}

// iconLinks returns the icons a page declares, best first.
func iconLinks(page []byte, base *url.URL) []string {
	type link struct {
		url  string
		size int
	}
	var links []link
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		if t.Data != "link" {
			continue
		}
		attr := map[string]string{}
		for _, a := range t.Attr {
			attr[a.Key] = a.Val
		}
		rel := strings.Fields(strings.ToLower(attr["rel"]))
		apple := slices.Contains(rel, "apple-touch-icon") || slices.Contains(rel, "apple-touch-icon-precomposed")
		if !apple && !slices.Contains(rel, "icon") {
			continue
		}
		u, err := base.Parse(strings.TrimSpace(attr["href"]))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.HasSuffix(u.Path, ".svg") {
			continue
		}
		width, _, _ := strings.Cut(strings.ToLower(attr["sizes"]), "x")
		size, _ := strconv.Atoi(width)
		if size == 0 && apple {
			size = 180 // the size it has unless stated
		}
		links = append(links, link{u.String(), size})
	}
	// Anything from 64 pixels up is sharp enough; beyond that, smaller is better.
	rank := func(l link) int {
		if l.size >= 64 {
			return 100_000 - l.size
		}
		return l.size
	}
	slices.SortStableFunc(links, func(a, b link) int { return cmp.Compare(rank(b), rank(a)) })
	var out []string
	for _, l := range links {
		if !slices.Contains(out, l.url) {
			out = append(out, l.url)
		}
	}
	return out[:min(len(out), iconAttempts-1)]
}

// updateIcons refreshes icons that are missing or old.
func (p *Poller) updateIcons(ctx context.Context) {
	feeds, err := p.store.FeedsWithDueIcon(ctx, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("listing due icons", "error", err)
		}
		return
	}
	for _, f := range feeds {
		icon, contentType, err := fetchIcon(ctx, f)
		if ctx.Err() != nil {
			return
		}
		next := time.Now().Add(iconTTL)
		if err != nil {
			slog.Info("fetching icon", "feed", f.URL, "error", err)
			next = time.Now().Add(iconRetry)
		}
		if err := p.store.SaveIcon(ctx, f.ID, icon, contentType, next); err != nil && ctx.Err() == nil {
			slog.Error("saving icon", "feed", f.URL, "error", err)
		}
	}
}
