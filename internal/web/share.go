package web

import (
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"rss-aggregator/internal/store"
)

var sharedPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="robots" content="noindex, noarchive"><title>{{(index . 0).Title}}</title></head><body>
{{range .}}<article><h1>{{.Title}}</h1><p>Published by {{.Source}}: {{.URL}}</p>
{{range .Paragraphs}}<p>{{.}}</p>
{{else}}<p>The text of this article is not available.</p>
{{end}}</article>
{{end}}</body></html>`))

// shareTTL is how long the last shared story stays public.
const shareTTL = time.Hour

// sharing is the one story that can be read under /summarize/.
type sharing struct {
	mu sync.Mutex
	id int64
	at time.Time // when the user chose it
}

// set makes a story the shared one, unless the user chose another one later.
func (c *sharing) set(id int64, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !at.Before(c.at) {
		c.id, c.at = id, at
	}
}

func (c *sharing) has(id int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return id == c.id && time.Since(c.at) < shareTTL
}

// share makes a story the one that can be read under /summarize/.
func (s *server) share(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r); ok {
		s.sharing.set(id, changedAt(r))
		w.WriteHeader(http.StatusNoContent)
	}
}

// shared shows the full text of the story the user shared last, without a
// login, so that ChatGPT can read it. Each story has its own address, as ChatGPT
// keeps a copy of what it read at an address and ignores Cache-Control.
func (s *server) shared(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ok = s.sharing.has(id)
	slog.Info("shared page requested", "item", id, "shown", ok, "method", r.Method, "agent", r.UserAgent())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, noarchive")
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), articlePatience)
	defer cancel()
	it, ok, err := s.store.Item(ctx, id)
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	type article struct {
		Title, Source, URL string
		Paragraphs         []string
	}
	items := append([]store.Item{it}, it.Others...)
	items = items[:min(len(items), summarizeAtOnce)]
	out := make([]article, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		out[i] = article{Title: it.Title, Source: it.FeedTitle, URL: it.URL}
		wg.Go(func() {
			text, err := s.fullText(ctx, it)
			if err != nil {
				slog.Info("reading article", "url", it.URL, "error", err)
				return
			}
			out[i].Paragraphs = strings.Split(text, "\n\n")
		})
	}
	wg.Wait()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := sharedPage.Execute(w, out); err != nil {
		slog.Warn("sending shared page", "error", err)
	}
}
