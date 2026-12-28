package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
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
	if q.View != store.Starred && q.View != store.All {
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

// story returns the opened form of a story, for app.js to put in its row. It
// does not mark it as read, as it may be a download for later.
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
	execute(w, http.StatusOK, pages["items"], "story", it)
}

// change applies fn to the item in the path.
func (s *server) change(w http.ResponseWriter, r *http.Request, fn func(id int64) error) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.reply(w, r, fn(id))
}

// reply answers a change to stories.
func (s *server) reply(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.sendUnread(w, r); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stories returns many opened stories by ID, for reading offline.
func (s *server) stories(w http.ResponseWriter, r *http.Request) {
	const limit = 100
	ids, err := parseIDs(strings.Split(r.FormValue("ids"), ","))
	if err != nil || len(ids) > limit {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	out := map[int64]string{}
	for _, id := range ids {
		it, ok, err := s.store.Item(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		if !ok {
			continue // deleted in the meantime
		}
		var b strings.Builder
		if err := pages["items"].ExecuteTemplate(&b, "story", it); err != nil {
			fail(w, err)
			return
		}
		out[id] = b.String()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Vary", "Accept-Encoding")
	var dst io.Writer = w
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		defer z.Close()
		dst = z
	}
	if err := json.NewEncoder(dst).Encode(out); err != nil {
		slog.Warn("sending stories", "error", err) // the client is gone
	}
}

func parseIDs(in []string) ([]int64, error) {
	var out []int64
	for _, v := range in {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// storyIDs lists the items of a story, for app.js to mark them as read.
func storyIDs(it store.Item) string {
	ids := []string{strconv.FormatInt(it.ID, 10)}
	for _, o := range it.Others {
		ids = append(ids, strconv.FormatInt(o.ID, 10))
	}
	return strings.Join(ids, ",")
}

// changedAt is when the user made a change, which may be long before a device
// could send it. A clock that runs ahead must not block later changes.
func changedAt(r *http.Request) time.Time {
	now := time.Now()
	ms, err := strconv.ParseInt(r.FormValue("at"), 10, 64)
	if at := time.UnixMilli(ms); err == nil && ms > 0 && at.Before(now) {
		return at
	}
	return now
}

func (s *server) markRead(w http.ResponseWriter, r *http.Request) {
	ids, err := parseIDs(strings.Split(r.FormValue("ids"), ","))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.reply(w, r, s.store.MarkRead(r.Context(), changedAt(r), ids...))
}

func (s *server) markUnread(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, func(id int64) error { return s.store.MarkUnread(r.Context(), changedAt(r), id) })
}

func (s *server) star(w http.ResponseWriter, r *http.Request) {
	// The wanted value is explicit, so a repeated request does no harm.
	s.change(w, r, func(id int64) error {
		return s.store.SetStarred(r.Context(), changedAt(r), id, r.FormValue("value") == "1")
	})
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

// anyStarred reports whether part of a story is starred.
func anyStarred(it store.Item) bool {
	return it.Starred || slices.ContainsFunc(it.Others, func(o store.Item) bool { return o.Starred })
}

// check has the feeds fetched now, for pulling to refresh.
func (s *server) check(w http.ResponseWriter, r *http.Request) {
	const (
		patience = 10 * time.Second // a slow site must not hold up the others
		recent   = 2 * time.Minute  // do not bother sites more often than this
	)
	if err := s.store.RefreshOlder(r.Context(), time.Now().Add(-recent)); err != nil {
		fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), patience)
	defer cancel()
	if err := s.poller.Check(ctx); err != nil {
		slog.Info("checking feeds takes long, answering before it is done", "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// news tells how many stories arrived after a list was loaded.
func (s *server) news(w http.ResponseWriter, r *http.Request) {
	after, err := strconv.ParseInt(r.FormValue("after"), 10, 64)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	n, err := s.store.CountNew(r.Context(), listParams(r).FeedID, after)
	if err != nil {
		fail(w, err)
		return
	}
	fmt.Fprint(w, n)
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
