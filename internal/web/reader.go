package web

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"rss-aggregator/internal/store"
)

// listParams reads which list the user is in from the request.
func listParams(r *http.Request) store.Query {
	q := store.Query{Status: store.Kept, View: r.FormValue("view")}
	if q.View != store.Saved && q.View != store.All {
		q.View = store.Unread
	}
	if id, err := strconv.ParseInt(r.FormValue("feed"), 10, 64); err == nil && id > 0 {
		q.FeedID = id
	}
	var c store.Cursor
	if _, err := fmt.Sscanf(r.FormValue("before"), "%d.%d", &c.SortAt, &c.ID); err == nil {
		q.Before = c
	}
	return q
}

// encode is the inverse of listParams, without the position.
func encode(q store.Query) template.URL {
	v := url.Values{"view": {q.View}}
	if q.FeedID != 0 {
		v.Set("feed", strconv.FormatInt(q.FeedID, 10))
	}
	return template.URL(v.Encode())
}

// page fetches one page and the cursor of the next, "" on the last page.
func (s *server) page(r *http.Request, q store.Query, list func(context.Context, store.Query) ([]store.Item, error)) (items []store.Item, older string, err error) {
	q.Limit = pageSize + 1
	if items, err = list(r.Context(), q); err != nil {
		return nil, "", err
	}
	if len(items) > pageSize {
		items = items[:pageSize]
		last := items[pageSize-1].Cursor
		older = fmt.Sprintf("%d.%d", last.SortAt, last.ID)
	}
	return items, older, nil
}

func (s *server) items(w http.ResponseWriter, r *http.Request) {
	q := listParams(r)
	items, older, err := s.page(r, q, s.store.Stories)
	if err != nil {
		fail(w, err)
		return
	}
	counts, err := s.store.Counts(r.Context(), q.FeedID)
	if err != nil {
		fail(w, err)
		return
	}
	feeds, err := s.store.Feeds(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "items", map[string]any{
		"Items": items, "Older": older, "Counts": counts, "Feeds": feeds, "Query": q, "List": encode(q),
		"First": q.Before.ID == 0,
	})
}

// hidden lists what was filtered out or recognized as a duplicate.
func (s *server) hidden(w http.ResponseWriter, r *http.Request) {
	q := listParams(r)
	q.View, q.FeedID, q.Status = "", 0, store.Filtered
	if r.FormValue("status") == store.Duplicate {
		q.Status = store.Duplicate
	}
	items, older, err := s.page(r, q, s.store.Items)
	if err != nil {
		fail(w, err)
		return
	}
	counts, err := s.store.Counts(r.Context(), 0)
	if err != nil {
		fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "hidden", map[string]any{"Items": items, "Older": older, "Counts": counts, "Status": q.Status})
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
	}
	return id, err == nil
}

// story returns the opened form of a story, for app.js to put in its row.
func (s *server) story(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	it, ok, err := s.store.Item(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	shown := []int64{it.ID}
	for _, o := range it.Others {
		shown = append(shown, o.ID)
	}
	if err := s.store.MarkRead(r.Context(), time.Now(), shown...); err != nil {
		fail(w, err)
		return
	}
	if err := s.sendUnread(w, r); err != nil {
		fail(w, err)
		return
	}
	execute(w, http.StatusOK, pages["items"], "story", it)
}

// change applies fn to the item in the path.
func (s *server) change(w http.ResponseWriter, r *http.Request, fn func(id int64) error) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := fn(id); err != nil {
		fail(w, err)
		return
	}
	if err := s.sendUnread(w, r); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) markUnread(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, func(id int64) error { return s.store.MarkUnread(r.Context(), id) })
}

func (s *server) save(w http.ResponseWriter, r *http.Request) {
	// The wanted value is explicit, so a repeated request does no harm.
	s.change(w, r, func(id int64) error { return s.store.SetSaved(r.Context(), id, r.FormValue("value") == "1") })
}

func (s *server) split(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, func(id int64) error { return s.store.SplitStory(r.Context(), id) })
}

// sources names the feeds that cover a story.
func sources(it store.Item) string {
	names := []string{it.FeedTitle}
	for _, o := range it.Others {
		if !slices.Contains(names, o.FeedTitle) {
			names = append(names, o.FeedTitle)
		}
	}
	return strings.Join(names, ", ")
}

// anyUnread reports whether part of a story is unread.
func anyUnread(it store.Item) bool {
	return !it.Read || slices.ContainsFunc(it.Others, func(o store.Item) bool { return !o.Read })
}

// anySaved reports whether part of a story is saved.
func anySaved(it store.Item) bool {
	return it.Saved || slices.ContainsFunc(it.Others, func(o store.Item) bool { return o.Saved })
}

func (s *server) markAllRead(w http.ResponseWriter, r *http.Request) {
	q := listParams(r)
	maxID, err := strconv.ParseInt(r.FormValue("max"), 10, 64)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.store.MarkAllRead(r.Context(), q.FeedID, maxID, time.Now()); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/?"+string(encode(q)), http.StatusSeeOther)
}
