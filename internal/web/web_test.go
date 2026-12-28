package web

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rss-aggregator/internal/fetch"
	"rss-aggregator/internal/filter"
	"rss-aggregator/internal/store"
)

// upstream serves feeds whose content tests can change.
type upstream struct {
	*httptest.Server
	mu    sync.Mutex
	feeds map[string]string
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{feeds: map[string]string{}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		body, ok := u.feeds[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) set(path, title string, items ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.feeds[path] = `<rss version="2.0"><channel><title>` + title + `</title>` + strings.Join(items, "") + `</channel></rss>`
}

func rssItem(link, title, category string, at time.Time) string {
	return fmt.Sprintf(`<item><guid>%[1]s</guid><link>%[1]s</link><title>%[2]s</title><category>%[3]s</category><pubDate>%[4]s</pubDate></item>`,
		link, title, category, at.UTC().Format(time.RFC1123Z))
}

func setup(t *testing.T) (*store.Store, *fetch.Poller) {
	s, err := store.Open(filepath.Join(t.TempDir(), "with space?.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, fetch.NewPoller(s, time.Hour, 30*24*time.Hour)
}

func refresh(t *testing.T, s *store.Store, p *fetch.Poller) {
	t.Helper()
	if err := s.RefreshAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.Poll(t.Context())
	feeds, err := s.Feeds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range feeds {
		if f.Error != "" {
			t.Fatalf("%s: %s", f.URL, f.Error)
		}
	}
}

func titles(t *testing.T, s *store.Store, status string) []string {
	t.Helper()
	items, err := s.Items(t.Context(), store.Query{Status: status, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		out = append(out, it.Title)
	}
	slices.Sort(out)
	return out
}

func expect(t *testing.T, s *store.Store, status string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := titles(t, s, status); !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", status, got, want)
	}
}

func TestPipeline(t *testing.T) {
	up := newUpstream(t)
	s, p := setup(t)
	now := time.Now()
	up.set("/a", "Feed A",
		rssItem("https://a.com/1", "Parliament passes the new budget", "Politics", now.Add(-2*time.Hour)),
		rssItem("https://a.com/2", "Local team wins again", "Sports", now.Add(-time.Hour)))
	if err := s.AddFeed(t.Context(), up.URL+"/a", ""); err != nil {
		t.Fatal(err)
	}
	refresh(t, s, p)
	expect(t, s, store.Kept, "Parliament passes the new budget", "Local team wins again")

	// A copy in a second feed arrives later, though it claims an older date.
	up.set("/b", "Feed B", rssItem("https://b.com/1", "Parliament passes the new budget | Feed B", "", now.Add(-3*time.Hour)))
	if err := s.AddFeed(t.Context(), up.URL+"/b", ""); err != nil {
		t.Fatal(err)
	}
	refresh(t, s, p)
	refresh(t, s, p) // must be idempotent
	expect(t, s, store.Kept, "Parliament passes the new budget", "Local team wins again")
	expect(t, s, store.Duplicate, "Parliament passes the new budget | Feed B")

	// Rules apply to stored items, and deleting them undoes that.
	if err := s.AddRule(t.Context(), filter.Rule{Action: "block", Field: "topic", Kind: "words", Pattern: "sports"}); err != nil {
		t.Fatal(err)
	}
	expect(t, s, store.Filtered, "Local team wins again")
	rules, err := s.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRule(t.Context(), rules[0].ID); err != nil {
		t.Fatal(err)
	}
	expect(t, s, store.Filtered)

	// Without the original, the copy takes its place.
	feeds, err := s.Feeds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteFeed(t.Context(), feeds[0].ID); err != nil {
		t.Fatal(err)
	}
	expect(t, s, store.Kept, "Parliament passes the new budget | Feed B")
	expect(t, s, store.Duplicate)
}

func TestStaleRevisionDoesNotOverwrite(t *testing.T) {
	s, _ := setup(t)
	if err := s.AddFeed(t.Context(), "https://a.com/feed", ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	save := func(title string, updated time.Time) {
		t.Helper()
		if err := s.SaveFetched(t.Context(), 1, store.Fetched{Items: []store.Item{{GUID: "1", Title: title, Updated: updated}}}, now, now); err != nil {
			t.Fatal(err)
		}
	}
	save("first", now.Add(-2*time.Hour))
	save("corrected", now.Add(-time.Hour))
	save("first", now.Add(-2*time.Hour))
	expect(t, s, store.Kept, "corrected")
}

func TestPruneKeepsLatestSnapshot(t *testing.T) {
	s, _ := setup(t)
	if err := s.AddFeed(t.Context(), "https://a.com/feed", ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	save := func(at time.Time, ids ...string) {
		t.Helper()
		var f store.Fetched
		for _, id := range ids {
			f.Items = append(f.Items, store.Item{GUID: id, Title: id})
		}
		if err := s.SaveFetched(t.Context(), 1, f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	save(now.Add(-90*24*time.Hour), "gone", "still listed")
	save(now.Add(-60*24*time.Hour), "still listed")
	if err := s.Prune(t.Context(), now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	expect(t, s, store.Kept, "still listed")
}

func TestSecondProcessIsLockedOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if other, err := store.Open(path); err == nil {
		other.Close()
		t.Fatal("opened the same database twice")
	}
}

func TestConcurrentWrites(t *testing.T) {
	up := newUpstream(t)
	s, p := setup(t)
	for i := range 20 {
		path := fmt.Sprintf("/%d", i)
		up.set(path, path, rssItem("https://a.com/same", "One story in every single feed", "", time.Now()))
		if err := s.AddFeed(t.Context(), up.URL+path, ""); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { p.Poll(t.Context()) })
	for i := range 5 {
		wg.Go(func() {
			r := filter.Rule{Action: "block", Field: "title", Kind: "words", Pattern: fmt.Sprintf("none%d", i)}
			if err := s.AddRule(t.Context(), r); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	expect(t, s, store.Kept, "One story in every single feed")
	if n := len(titles(t, s, store.Duplicate)); n != 19 {
		t.Errorf("%d duplicates, want 19", n)
	}
}

func TestHTTP(t *testing.T) {
	up := newUpstream(t)
	s, p := setup(t)
	up.set("/feed", "Feed &amp; Co", rssItem("https://a.com/1", "&lt;script&gt;alert(1)&lt;/script&gt;", "News", time.Now()))
	up.mu.Lock()
	up.feeds["/"] = `<html><head><link rel="alternate" type="application/rss+xml" href="/feed"></head></html>`
	up.mu.Unlock()
	h := Handler(s, p, "secret", nil, false)
	do := func(method, target string, form url.Values, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetBasicAuth("me", "secret")
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	if w := do("GET", "/", nil, "Authorization", ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?next=%2F" {
		t.Errorf("without password: %d", w.Code)
	}
	subscribe := url.Values{"url": {up.URL + "/"}}
	if w := do("POST", "/feeds", subscribe, "Sec-Fetch-Site", "cross-site"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site post: %d", w.Code)
	}
	if w := do("POST", "/feeds", subscribe); w.Code != http.StatusSeeOther {
		t.Fatalf("subscribe through a web page: %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/feeds", subscribe); w.Code != http.StatusConflict {
		t.Errorf("subscribe twice: %d", w.Code)
	}
	refresh(t, s, p)

	for _, path := range []string{"/", "/?view=starred", "/?view=all&feed=1", "/hidden", "/hidden?status=duplicate", "/items/1", "/feeds", "/rules", "/opml"} {
		w := do("GET", path, nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "<script>alert") {
			t.Errorf("GET %s: %d", path, w.Code)
		}
	}
	w := do("GET", "/feed.atom", nil)
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	if len(feed.Entries) != 1 || feed.Entries[0].Link.Href != "https://a.com/1" || feed.Entries[0].Source.Title != "Feed & Co" {
		t.Errorf("unexpected feed: %+v", feed)
	}
	if w := do("GET", "/feed.atom", nil, "If-None-Match", w.Header().Get("ETag")); w.Code != http.StatusNotModified {
		t.Errorf("conditional request: %d", w.Code)
	}
	// Nothing but the password gives access to the published feed.
	if w := do("GET", "/feed.atom", nil, "Authorization", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("feed without password: %d", w.Code)
	}
	if w := do("POST", "/rules", url.Values{"action": {"block"}, "field": {"title"}, "kind": {"regex"}, "pattern": {"("}}); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad regex: %d", w.Code)
	}
}

func TestCleanContent(t *testing.T) {
	got := string(cleanContent(`<p onclick="x()">Hi</p><script>alert(1)</script><a href="javascript:alert(1)">bad</a>`+
		`<a href="/more">more</a><img src="pic.jpg" onerror="x()"><img src="https://t.co/p" width="1">`+
		`<iframe src="https://video.example/1"></iframe><form action="/logout"><button>x</button></form><style>*{display:none}</style>`,
		"https://site.example/a/story"))
	for _, bad := range []string{"script", "onclick", "onerror", "t.co", "<iframe", "<form", "<button", "display"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q left in %s", bad, got)
		}
	}
	for _, good := range []string{"<p>Hi</p>", `href="https://site.example/more"`, `src="https://site.example/a/pic.jpg"`, `href="https://video.example/1"`} {
		if !strings.Contains(got, good) {
			t.Errorf("%q missing from %s", good, got)
		}
	}
}

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		"/items/1?view=all": "/items/1?view=all", "": "/", "https://evil.example": "/", "//evil.example": "/", `/\evil.example`: "/", "x": "/",
	} {
		if got := localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReading(t *testing.T) {
	s, p := setup(t)
	h := Handler(s, p, "secret", nil, false)
	var cookie string
	do := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	counts := func() store.Counts {
		t.Helper()
		c, err := s.Counts(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := s.AddFeed(t.Context(), "https://a.com/feed", "A"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	save := func(at time.Time, ids ...string) {
		t.Helper()
		f := store.Fetched{Title: "A"}
		for i, id := range ids {
			f.Items = append(f.Items, store.Item{GUID: id, Title: id, Published: at.Add(time.Duration(i-10) * time.Minute)})
		}
		if err := s.SaveFetched(t.Context(), 1, f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	save(now.Add(-90*24*time.Hour), "one", "two", "three")

	if w := do("POST", "/login", url.Values{"password": {"wrong"}}); w.Code != http.StatusUnauthorized || w.Header().Get("Set-Cookie") != "" {
		t.Errorf("wrong password: %d", w.Code)
	}
	if w := do("POST", "/items/1/starred", url.Values{"value": {"1"}}); w.Code != http.StatusUnauthorized {
		t.Errorf("star without login: %d", w.Code)
	}
	w := do("POST", "/login", url.Values{"password": {"secret"}, "next": {"/feeds"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/feeds" {
		t.Fatalf("login: %d", w.Code)
	}
	cookie, _, _ = strings.Cut(w.Header().Get("Set-Cookie"), ";")

	do("POST", "/read?ids=2", nil)
	if c := counts(); c.Unread != 2 {
		t.Errorf("unread after opening one: %d", c.Unread)
	}
	do("POST", "/read?ids=3,1", nil)
	do("POST", "/items/1/unread", nil)
	do("POST", "/items/1/starred", url.Values{"value": {"1"}})
	do("POST", "/items/1/starred", url.Values{"value": {"1"}}) // a retry changes nothing
	if c := counts(); c.Unread != 1 || c.Starred != 1 {
		t.Errorf("counts = %+v", c)
	}

	// An article arriving after the list was loaded stays unread.
	seen := counts().MaxID
	save(now, "four")
	do("POST", "/read-all", url.Values{"max": {fmt.Sprint(seen)}})
	if c := counts(); c.Unread != 1 {
		t.Errorf("unread after marking all: %d", c.Unread)
	}
	// Starred articles outlive the retention period.
	if err := s.Prune(t.Context(), now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	expect(t, s, store.Kept, "one", "four")

	do("POST", "/logout", nil)
	if w := do("GET", "/", nil); w.Code != http.StatusSeeOther {
		t.Errorf("old session after logout: %d", w.Code)
	}
}

func TestStories(t *testing.T) {
	up := newUpstream(t)
	s, p := setup(t)
	h := Handler(s, p, "", nil, false)
	now := time.Now()
	up.set("/a", "Feed A",
		rssItem("https://a.com/1", "Lawmakers Warn Trump Against Military Action in Cuba", "", now.Add(-3*time.Hour)),
		rssItem("https://a.com/2", "Bakery wins prize for sourdough", "", now.Add(-2*time.Hour)))
	up.set("/b", "Feed B", rssItem("https://b.com/1", "Lawmakers warn Trump not to attack Cuba as US flexes its muscle", "", now.Add(-time.Hour)))
	for _, path := range []string{"/a", "/b"} {
		if err := s.AddFeed(t.Context(), up.URL+path, ""); err != nil {
			t.Fatal(err)
		}
	}
	refresh(t, s, p)
	if err := s.GroupStories(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	do := func(method, target string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, target, nil))
		if w.Code >= 400 {
			t.Fatalf("%s %s: %d", method, target, w.Code)
		}
		return w.Body.String()
	}
	check := func(step string, unread, starred, all int) {
		t.Helper()
		c, err := s.Counts(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if c.Unread != unread || c.Starred != starred || c.All != all {
			t.Errorf("%s: %+v, want %d unread, %d starred, %d in all", step, c, unread, starred, all)
		}
		for view, want := range map[string]int{"unread": unread, "starred": starred, "all": all} {
			if got := strings.Count(do("GET", "/?view="+view), `data-story=`); got != want {
				t.Errorf("%s: %d rows in %s, want %d", step, got, view, want)
			}
		}
	}
	items, err := s.Stories(t.Context(), store.Query{View: store.All, Limit: 10})
	if err != nil || len(items) != 2 || len(items[0].Others) != 1 {
		t.Fatalf("stories = %+v, %v", items, err)
	}
	lead, other, bakery := items[0].ID, items[0].Others[0].ID, items[1].ID
	check("start", 2, 0, 2)

	if page := do("GET", fmt.Sprintf("/items/%d", lead)); !strings.Contains(page, "Also covered by") || strings.Contains(page, "<html") {
		t.Error("the story is not a fragment with the other article")
	}
	check("downloaded", 2, 0, 2) // that alone does not mark it read
	do("POST", fmt.Sprintf("/read?ids=%d,%d,%d", lead, other, bakery))
	check("opened both", 0, 0, 2)
	do("POST", fmt.Sprintf("/items/%d/unread", lead))
	do("POST", fmt.Sprintf("/items/%d/starred?value=1", other))
	check("unread and starred", 1, 1, 2)
	if got := strings.Count(do("GET", "/feed.atom"), "<entry>"); got != 3 {
		t.Errorf("%d entries in the published feed, want 3", got)
	}
	do("POST", fmt.Sprintf("/items/%d/split", other))
	if err := s.GroupStories(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	check("split", 2, 2, 3)
}

func TestShortNames(t *testing.T) {
	feeds := []store.Feed{{Title: "CBC | Top Stories News"}, {Title: "CBC | World News"}, {Title: "NYT > Top Stories"},
		{Title: "Science & technology", Label: "Economist"}, {Title: "Plain"}}
	want := []string{"Top Stories News", "World News", "NYT", "Economist", "Plain"}
	if got := shortNames(feeds); !slices.Equal(got, want) {
		t.Errorf("shortNames = %q, want %q", got, want)
	}
}

func TestBar(t *testing.T) {
	s, p := setup(t)
	h := Handler(s, p, "", nil, false)
	do := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, target, nil))
		return w
	}
	order := func() string {
		t.Helper()
		feeds, err := s.Feeds(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out string
		for _, f := range feeds {
			out += f.Title
		}
		return out
	}
	for _, name := range []string{"A", "B", "C"} {
		if err := s.AddFeed(t.Context(), "https://example.com/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	do("POST", "/feeds/3/move?to=earlier")
	do("POST", "/feeds/1/move?to=earlier") // already first
	if got := order(); got != "ACB" {
		t.Errorf("order = %s", got)
	}
	if w := do("POST", "/feeds/2/label?label=+Bee+"); w.Code != http.StatusSeeOther || !strings.Contains(do("GET", "/").Body.String(), "<span>Bee</span>") {
		t.Error("the short name is not in the bar")
	}

	now := time.Now()
	if err := s.SaveFetched(t.Context(), 1, store.Fetched{Title: "A", Items: []store.Item{{GUID: "1", Title: "x"}}}, now, now); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(do("GET", "/").Body.String(), `class="new"`); got != 1 {
		t.Errorf("%d feeds with a dot, want 1", got)
	}
	if got := do("POST", "/read?ids=1").Header().Values("X-Unread-Feeds"); !slices.Equal(got, []string{""}) {
		t.Errorf("unread feeds after reading = %q", got)
	}
	if got := do("POST", "/items/1/unread").Header().Get("X-Unread-Feeds"); got != "1" {
		t.Errorf("unread feeds after marking unread = %q", got)
	}

	if w := do("GET", "/feeds/1/icon"); w.Code != http.StatusNotFound {
		t.Errorf("missing icon: %d", w.Code)
	}
	if err := s.SaveIcon(t.Context(), 1, []byte("icon"), "image/png", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIcon(t.Context(), 1, nil, "", now); err != nil { // a failed refresh keeps it
		t.Fatal(err)
	}
	if w := do("GET", "/feeds/1/icon?v=1"); w.Body.String() != "icon" || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("icon: %d %q", w.Code, w.Body)
	}
}

func TestLateChanges(t *testing.T) {
	s, p := setup(t)
	h := Handler(s, p, "", nil, false)
	do := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, target, nil))
		return w
	}
	if err := s.AddFeed(t.Context(), "https://a.com/feed", "A"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.SaveFetched(t.Context(), 1, store.Fetched{Title: "A", Items: []store.Item{{GUID: "1", Title: "x"}}}, now, now); err != nil {
		t.Fatal(err)
	}
	at := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	expectState := func(step string, read, starred bool) {
		t.Helper()
		it, _, err := s.Item(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if it.Read != read || it.Starred != starred {
			t.Errorf("%s: read %v, starred %v", step, it.Read, it.Starred)
		}
	}
	do("POST", fmt.Sprintf("/items/1/unread?at=%d", at(-time.Hour)))
	do("POST", fmt.Sprintf("/items/1/starred?value=1&at=%d", at(-time.Hour)))
	do("POST", fmt.Sprintf("/read?ids=1&at=%d", at(-2*time.Hour)))
	do("POST", fmt.Sprintf("/items/1/starred?value=0&at=%d", at(-2*time.Hour)))
	expectState("older changes that arrive late", false, true)
	do("POST", fmt.Sprintf("/read?ids=1&at=%d", at(-30*time.Minute)))
	expectState("newer change", true, true)
	do("POST", fmt.Sprintf("/read?ids=1&at=%d", at(24*time.Hour))) // a clock that runs ahead
	do("POST", "/items/1/unread")
	expectState("after a change from the future", false, true)

	var stories map[string]string
	w := do("GET", "/stories?ids=1,99")
	if err := json.Unmarshal(w.Body.Bytes(), &stories); err != nil || len(stories) != 1 || !strings.Contains(stories["1"], `data-ids="1"`) {
		t.Errorf("stories = %v, %v", stories, err)
	}
	expectState("after downloading", false, true)
	if w := do("GET", "/stories?ids=x"); w.Code != http.StatusBadRequest {
		t.Errorf("bad ids: %d", w.Code)
	}
}

func TestSmallerPhoto(t *testing.T) {
	const big = "https://npr.brightspotcdn.com/dims3/crop/6000x4000+0+0/resize/6000x4000!/quality/85/?url=x"
	for in, want := range map[string]string{
		big: "https://npr.brightspotcdn.com/dims3/crop/6000x4000+0+0/resize/1200x800!/quality/85/?url=x",
		"https://npr.brightspotcdn.com/resize/800x600!/x": "https://npr.brightspotcdn.com/resize/800x600!/x",
		"https://other.example/resize/6000x4000!/x":       "https://other.example/resize/6000x4000!/x",
	} {
		if got := smallerPhoto(in); got != want {
			t.Errorf("smallerPhoto(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckNow(t *testing.T) {
	up := newUpstream(t)
	s, p := setup(t)
	h := Handler(s, p, "", nil, false)
	do := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, target, nil))
		return w
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { p.Run(ctx) })
	defer wg.Wait() // before the database closes
	defer cancel()

	now := time.Now()
	up.set("/a", "A", rssItem("https://a.com/1", "one", "", now))
	if err := s.AddFeed(t.Context(), up.URL+"/a", ""); err != nil {
		t.Fatal(err)
	}
	if w := do("POST", "/check"); w.Code != http.StatusNoContent {
		t.Fatalf("check: %d", w.Code)
	}
	expect(t, s, store.Kept, "one") // it waited for the fetch

	up.set("/a", "A", rssItem("https://a.com/1", "one", "", now), rssItem("https://a.com/2", "two", "", now))
	do("POST", "/check")
	expect(t, s, store.Kept, "one") // checked a moment ago

	if err := s.SaveUnchanged(t.Context(), 1, now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	do("POST", "/check")
	expect(t, s, store.Kept, "one", "two")
	for target, want := range map[string]string{"/news?after=0": "2", "/news?after=1": "1", "/news?after=2": "0", "/news?after=0&feed=9": "0"} {
		if got := do("GET", target).Body.String(); got != want {
			t.Errorf("%s = %s, want %s", target, got, want)
		}
	}
}
