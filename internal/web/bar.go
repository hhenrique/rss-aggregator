package web

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"rss-aggregator/internal/store"
)

// barFeed is a feed in the bottom bar.
type barFeed struct {
	store.Feed
	Short   string
	Initial string
	Hue     int
}

func (s *server) bar(r *http.Request) ([]barFeed, error) {
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		return nil, err
	}
	short := shortNames(feeds)
	out := make([]barFeed, len(feeds))
	for i, f := range feeds {
		initial := "?"
		if n := strings.IndexFunc(short[i], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }); n >= 0 {
			first, _ := utf8.DecodeRuneInString(short[i][n:])
			initial = string(unicode.ToUpper(first))
		}
		// Steps of the golden angle keep neighbors apart.
		out[i] = barFeed{Feed: f, Short: short[i], Initial: initial, Hue: int(f.ID * 137 % 360)}
	}
	return out, nil
}

// shortNames returns the user's short names, or guesses them from titles such
// as "CBC | World News": the first part, or the rest if feeds share the first.
func shortNames(feeds []store.Feed) []string {
	split := func(title string) (head, tail string) {
		at, size := len(title), 0
		for _, sep := range []string{" | ", " > ", " - ", " – ", " — ", ": ", " · "} {
			if i := strings.Index(title, sep); i > 0 && i < at {
				at, size = i, len(sep)
			}
		}
		return title[:at], title[at+size:]
	}
	heads := map[string]int{}
	for _, f := range feeds {
		if f.Label == "" {
			head, _ := split(f.Name())
			heads[head]++
		}
	}
	out := make([]string, len(feeds))
	for i, f := range feeds {
		head, tail := split(f.Name())
		if heads[head] > 1 {
			head = cmp.Or(tail, head)
		}
		out[i] = cmp.Or(f.Label, head)
	}
	return out
}

// sendUnread tells app.js which feeds have unread stories, to update the bar.
func (s *server) sendUnread(w http.ResponseWriter, r *http.Request) error {
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		return err
	}
	var ids []string
	for _, f := range feeds {
		if f.Unread > 0 {
			ids = append(ids, strconv.FormatInt(f.ID, 10))
		}
	}
	w.Header().Set("X-Unread-Feeds", strings.Join(ids, ","))
	return nil
}

func (s *server) icon(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	icon, contentType, err := s.store.Icon(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if icon == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Write(icon)
}

func (s *server) setLabel(w http.ResponseWriter, r *http.Request) {
	const limit = 20
	label := []rune(strings.TrimSpace(r.FormValue("label")))
	label = label[:min(len(label), limit)]
	s.changeFeed(w, r, func(id int64) error { return s.store.SetLabel(r.Context(), id, string(label)) })
}

func (s *server) moveFeed(w http.ResponseWriter, r *http.Request) {
	s.changeFeed(w, r, func(id int64) error { return s.store.MoveFeed(r.Context(), id, r.FormValue("to") == "earlier") })
}

// changeFeed applies fn and returns to the feed in the settings.
func (s *server) changeFeed(w http.ResponseWriter, r *http.Request, fn func(id int64) error) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := fn(id); err != nil {
		fail(w, err)
		return
	}
	n := strconv.FormatInt(id, 10)
	http.Redirect(w, r, "/feeds?open="+n+"#f"+n, http.StatusSeeOther)
}
