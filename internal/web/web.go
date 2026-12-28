// Package web serves the admin pages and the published feeds.
package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"rss-aggregator/internal/fetch"
	"rss-aggregator/internal/filter"
	"rss-aggregator/internal/store"
	"rss-aggregator/internal/summary"
)

//go:embed templates static
var files embed.FS

var pages = func() map[string]*template.Template {
	funcs := template.FuncMap{
		"ago":           ago,
		"words":         words,
		"content":       func(it store.Item) template.HTML { return cleanContent(it.Content, it.URL) },
		"inc":           func(n int) int { return n + 1 },
		"sources":       sources,
		"anyUnread":     anyUnread,
		"anyStarred":    anyStarred,
		"storyIDs":      storyIDs,
		"summaryHTML":   summaryHTML,
		"scriptVersion": func() string { return scriptVersion },
		"id":            func(n int64) string { return strconv.FormatInt(n, 10) },
		"shorten":       shorten,
		"fieldLabel":    func(field string) string { return cmp.Or(fieldLabels[field], field) },
	}
	out := map[string]*template.Template{}
	for _, name := range []string{"items", "hidden", "feeds", "rules", "login"} {
		out[name] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/story.html", "templates/settings.html", "templates/"+name+".html"))
	}
	return out
}()

var fieldLabels = map[string]string{
	"topic": "Tags and link section", "title": "Title", "content": "Article text", "author": "Author",
	"category": "Tags", "url": "Link", "any": "Everything",
}

// words splits a comma-separated pattern for display.
func words(pattern string) []string {
	var out []string
	for w := range strings.SplitSeq(pattern, ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func shorten(s string) string {
	const limit = 40
	if r := []rune(s); len(r) > limit {
		return strings.TrimRight(string(r[:limit]), ", ") + "…"
	}
	return s
}

// scriptVersion makes browsers load new scripts right after an update.
var scriptVersion = func() string {
	hash := sha256.New()
	for _, name := range []string{"static/app.js", "static/db.js"} {
		body, err := files.ReadFile(name)
		if err != nil {
			panic(err) // it is embedded
		}
		hash.Write(body)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))[:12]
}()

const (
	pageSize  = 50
	feedLimit = 200
	maxUpload = 5 << 20

	// sportsWords is matched against categories and URL sections only, so a
	// general article that mentions football in passing is not hidden.
	sportsWords = "sport, sports, football, soccer, basketball, baseball, tennis, golf, cricket, rugby, hockey, boxing, " +
		"cycling, motorsport, formula 1, f1, nfl, nba, mlb, nhl, ufc, mma, olympics, premier league, champions league"
)

type server struct {
	store    *store.Store
	poller   *fetch.Poller
	password string
	model    summary.Model // nil if the server does not write summaries
	chatGPT  bool          // offer to ask ChatGPT in the browser instead
	article  func(ctx context.Context, url string) (string, error)

	summaries singleflight.Group // by item
	articles  singleflight.Group // by item
	sharing   sharing
}

// Handler returns the app's HTTP handler. A non-empty password protects
// everything except the health check and the login page. Without a model,
// it does not write summaries. With chatGPT, stories get a link that has ChatGPT
// summarize them in the browser.
func Handler(s *store.Store, p *fetch.Poller, password string, model summary.Model, chatGPT bool) http.Handler {
	return (&server{store: s, poller: p, password: password, model: model, chatGPT: chatGPT, article: fetch.Article}).handler()
}

func (srv *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.items)
	mux.HandleFunc("GET /feed.atom", srv.atom)
	mux.HandleFunc("GET /hidden", srv.hidden)
	mux.HandleFunc("GET /items/{id}", srv.story)
	mux.HandleFunc("GET /stories", srv.stories)
	mux.HandleFunc("GET /news", srv.news)
	mux.HandleFunc("POST /check", srv.check)
	mux.HandleFunc("POST /read", srv.markRead)
	mux.HandleFunc("POST /items/{id}/unread", srv.markUnread)
	mux.HandleFunc("POST /items/{id}/starred", srv.star)
	mux.HandleFunc("POST /items/{id}/split", srv.split)
	mux.HandleFunc("POST /items/{id}/summary", srv.summarize)
	mux.HandleFunc("POST /items/{id}/share", srv.share)
	mux.HandleFunc("POST /read-all", srv.markAllRead)
	mux.HandleFunc("POST /logout", srv.logout)
	mux.HandleFunc("GET /feeds", srv.feeds)
	mux.HandleFunc("POST /feeds", srv.addFeed)
	mux.HandleFunc("POST /feeds/{id}/delete", srv.deleteFeed)
	mux.HandleFunc("GET /feeds/{id}/icon", srv.icon)
	mux.HandleFunc("POST /feeds/{id}/label", srv.setLabel)
	mux.HandleFunc("POST /feeds/{id}/move", srv.moveFeed)
	mux.HandleFunc("POST /refresh", srv.refresh)
	mux.HandleFunc("POST /opml", srv.importOPML)
	mux.HandleFunc("GET /opml", srv.exportOPML)
	mux.HandleFunc("GET /rules", srv.rules)
	mux.HandleFunc("POST /rules", srv.addRule)
	mux.HandleFunc("POST /rules/{id}/delete", srv.deleteRule)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	root.HandleFunc("GET /login", srv.loginPage)
	root.HandleFunc("GET /summarize/{id}", srv.shared)
	root.HandleFunc("POST /login", srv.login)
	root.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		// The service worker downloads photos from other sites.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src *")
		http.ServeFileFS(w, r, files, "static/sw.js")
	})
	root.Handle("GET /static/", http.FileServerFS(files))
	root.Handle("/", srv.auth(mux))
	return http.NewCrossOriginProtection().Handler(secure(root))
}

// secure limits what a page can do, in case hostile feed content ever gets
// past the sanitizer. Referrers stay on this site, so that others do not learn about it.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src * data:; media-src *; style-src 'unsafe-inline'; "+
			"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-cache")
		if r.Method == http.MethodGet && r.URL.Query().Has("v") { // the address changes with the content
			h.Set("Cache-Control", "private, max-age=31536000, immutable")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, page string, data map[string]any) {
	data["Page"] = page
	if page != "login" {
		bar, err := s.bar(r)
		if err != nil {
			fail(w, err)
			return
		}
		data["Bar"] = bar
		data["CanLogOut"] = s.password != ""
		data["Summaries"] = s.model != nil
		data["ChatGPT"] = s.chatGPT
	}
	execute(w, status, pages[page], "layout.html", data)
}

func execute(w http.ResponseWriter, status int, t *template.Template, name string, data any) {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

func fail(w http.ResponseWriter, err error) {
	slog.Error("handling request", "error", err)
	http.Error(w, "internal error, see the log", http.StatusInternalServerError)
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero():
		return "never"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// --- Feeds ---

func (s *server) feeds(w http.ResponseWriter, r *http.Request) {
	s.feedsPage(w, r, http.StatusOK, "", "")
}

func (s *server) feedsPage(w http.ResponseWriter, r *http.Request, status int, problem, input string) {
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	names := map[string]int{} // feeds sharing a name are told apart by address
	for _, f := range feeds {
		names[f.Name()]++
	}
	s.render(w, r, status, "feeds", map[string]any{"Names": names, "Problem": problem, "Input": input, "Open": r.FormValue("open")})
}

func (s *server) addFeed(w http.ResponseWriter, r *http.Request) {
	input := r.FormValue("url")
	feedURL, title, err := fetch.Discover(r.Context(), input)
	if err != nil {
		s.feedsPage(w, r, http.StatusUnprocessableEntity, "Could not add the feed: "+err.Error()+".", input)
		return
	}
	switch err := s.store.AddFeed(r.Context(), feedURL, title); {
	case errors.Is(err, store.ErrFeedExists):
		s.feedsPage(w, r, http.StatusConflict, "You are already subscribed to this feed.", input)
		return
	case err != nil:
		fail(w, err)
		return
	}
	s.poller.Wake()
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

func (s *server) deleteFeed(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.store.DeleteFeed, "/feeds")
}

func (s *server) deleteByID(w http.ResponseWriter, r *http.Request, del func(context.Context, int64) error, back string) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := del(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *server) refresh(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RefreshAll(r.Context()); err != nil {
		fail(w, err)
		return
	}
	s.poller.Wake()
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

// --- Rules ---

func (s *server) rules(w http.ResponseWriter, r *http.Request) {
	s.rulesPage(w, r, http.StatusOK, "", filter.Rule{Action: filter.Block, Field: "topic", Kind: "words"})
}

func (s *server) rulesPage(w http.ResponseWriter, r *http.Request, status int, problem string, form filter.Rule) {
	rules, err := s.store.Rules(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	s.render(w, r, status, "rules", map[string]any{
		"Rules": rules, "Feeds": feeds, "Problem": problem, "Form": form,
		"Fields": filter.Fields, "SportsWords": sportsWords,
		"HasSports": slices.ContainsFunc(rules, func(r filter.Rule) bool { return r.Pattern == sportsWords }),
	})
}

func (s *server) addRule(w http.ResponseWriter, r *http.Request) {
	feedID, _ := strconv.ParseInt(r.FormValue("feed"), 10, 64)
	rule := filter.Rule{
		FeedID: feedID, Action: r.FormValue("action"), Field: r.FormValue("field"),
		Kind: r.FormValue("kind"), Pattern: strings.TrimSpace(r.FormValue("pattern")),
	}
	if _, err := filter.Compile([]filter.Rule{rule}); err != nil {
		s.rulesPage(w, r, http.StatusUnprocessableEntity, "Could not add the rule: "+err.Error()+".", rule)
		return
	}
	if err := s.store.AddRule(r.Context(), rule); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/rules", http.StatusSeeOther)
}

func (s *server) deleteRule(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.store.DeleteRule, "/rules")
}

// --- Published feed ---

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID         string         `xml:"id"`
	Title      string         `xml:"title"`
	Link       *atomLink      `xml:"link"`
	Published  string         `xml:"published"`
	Updated    string         `xml:"updated"`
	Author     string         `xml:"author>name"`
	Categories []atomCategory `xml:"category"`
	Content    atomContent    `xml:"content"`
	Source     atomSource     `xml:"source"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
}

type atomCategory struct {
	Term string `xml:"term,attr"`
}

type atomContent struct {
	Type string `xml:"type,attr"`
	Base string `xml:"http://www.w3.org/XML/1998/namespace base,attr,omitempty"`
	Body string `xml:",chardata"`
}

type atomSource struct {
	ID    string `xml:"id"`
	Title string `xml:"title"`
}

// atom publishes the kept items, of all feeds or of the one given by ?feed=.
func (s *server) atom(w http.ResponseWriter, r *http.Request) {
	var feedID int64
	if v := r.FormValue("feed"); v != "" {
		var err error
		if feedID, err = strconv.ParseInt(v, 10, 64); err != nil || feedID <= 0 {
			http.NotFound(w, r)
			return
		}
	}
	items, err := s.store.Items(r.Context(), store.Query{Status: store.Kept, FeedID: feedID, Limit: feedLimit})
	if err != nil {
		fail(w, err)
		return
	}
	out := atomFeed{ID: "urn:rss-aggregator:all", Title: "RSS aggregator"}
	if feedID != 0 {
		out.ID = fmt.Sprintf("urn:rss-aggregator:feed:%d", feedID)
		if len(items) > 0 {
			out.Title = items[0].FeedTitle
		}
	}
	var latest time.Time
	for _, it := range items {
		updated := it.Published
		if it.Updated.After(updated) {
			updated = it.Updated
		}
		if updated.After(latest) {
			latest = updated
		}
		// Derived from the source, so it survives re-subscribing or losing the
		// database without everything turning unread.
		id := sha256.Sum256([]byte(it.FeedURL + "\x00" + it.GUID))
		e := atomEntry{
			ID:        fmt.Sprintf("urn:rss-aggregator:item:%x", id[:16]),
			Title:     it.Title,
			Published: it.Published.UTC().Format(time.RFC3339),
			Updated:   updated.UTC().Format(time.RFC3339),
			Author:    it.FeedTitle,
			Content:   atomContent{Type: "html", Base: it.URL, Body: it.Content},
			Source:    atomSource{ID: it.FeedURL, Title: it.FeedTitle},
		}
		if it.Author != "" {
			e.Author = it.Author + " · " + it.FeedTitle
		}
		if it.URL != "" {
			e.Link = &atomLink{it.URL}
		}
		for _, c := range it.Categories {
			e.Categories = append(e.Categories, atomCategory{c})
		}
		out.Entries = append(out.Entries, e)
	}
	out.Updated = latest.UTC().Format(time.RFC3339)
	body, err := xml.Marshal(out)
	if err != nil {
		fail(w, err)
		return
	}
	body = append([]byte(xml.Header), body...)
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(body)))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body)) // answers 304s
}

// --- OPML ---

type opml struct {
	XMLName  xml.Name  `xml:"opml"`
	Version  string    `xml:"version,attr"`
	Title    string    `xml:"head>title"`
	Outlines []outline `xml:"body>outline"`
}

type outline struct {
	Type     string    `xml:"type,attr,omitempty"`
	Text     string    `xml:"text,attr"`
	Title    string    `xml:"title,attr,omitempty"`
	XMLURL   string    `xml:"xmlUrl,attr,omitempty"`
	HTMLURL  string    `xml:"htmlUrl,attr,omitempty"`
	Outlines []outline `xml:"outline"`
}

func (s *server) importOPML(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, _, err := r.FormFile("file")
	if err != nil {
		s.feedsPage(w, r, http.StatusBadRequest, "Choose an OPML file of at most 5 MB.", "")
		return
	}
	defer file.Close()
	defer r.MultipartForm.RemoveAll()
	var doc opml
	if err := xml.NewDecoder(file).Decode(&doc); err != nil {
		s.feedsPage(w, r, http.StatusUnprocessableEntity, "That is not a valid OPML file: "+err.Error()+".", "")
		return
	}
	var add func([]outline) error
	add = func(outlines []outline) error {
		for _, o := range outlines {
			if u, err := url.Parse(strings.TrimSpace(o.XMLURL)); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
				title := o.Title
				if title == "" {
					title = o.Text
				}
				if err := s.store.AddFeed(r.Context(), u.String(), title); err != nil && !errors.Is(err, store.ErrFeedExists) {
					return err
				}
			}
			if err := add(o.Outlines); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add(doc.Outlines); err != nil {
		fail(w, err)
		return
	}
	s.poller.Wake()
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

func (s *server) exportOPML(w http.ResponseWriter, r *http.Request) {
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	doc := opml{Version: "2.0", Title: "RSS aggregator subscriptions"}
	for _, f := range feeds {
		doc.Outlines = append(doc.Outlines, outline{Type: "rss", Text: f.Name(), Title: f.Name(), XMLURL: f.URL, HTMLURL: f.SiteURL})
	}
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="subscriptions.opml"`)
	w.Write(append([]byte(xml.Header), body...))
}
