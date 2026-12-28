package web

import (
	"cmp"
	"context"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rss-aggregator/internal/filter"
	"rss-aggregator/internal/store"
	"rss-aggregator/internal/summary"
)

const (
	fullText         = 200 // words; a feed that sends this many sends whole articles
	summaryPatience  = 100 * time.Second
	articlePatience  = 25 * time.Second
	articleRetry     = 10 * time.Minute
	summarizeAtOnce  = 6 // articles of one story
	summaryListStart = "- "
)

// summarize writes a summary of a story, and answers with the opened story.
func (s *server) summarize(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.model == nil {
		http.Error(w, "Summaries are not set up on the server.", http.StatusNotFound)
		return
	}
	again := r.FormValue("again") == "1"
	// Two requests for the same story, such as from two devices, share one
	// summary. It is finished and kept even if the phone gives up waiting.
	_, err, _ := s.summaries.Do(strconv.FormatInt(id, 10), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), summaryPatience)
		defer cancel()
		return nil, s.writeSummary(ctx, id, again)
	})
	if err != nil {
		if e, ok := errors.AsType[*summary.Error](err); ok {
			slog.Warn("summarizing", "item", id, "error", err)
			http.Error(w, e.Message, http.StatusBadGateway)
			return
		}
		fail(w, err)
		return
	}
	s.story(w, r)
}

func (s *server) writeSummary(ctx context.Context, id int64, again bool) error {
	it, ok, err := s.store.Item(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return &summary.Error{Message: "This story was deleted."}
	}
	if it.Summary != nil && !again {
		return nil
	}
	items := append([]store.Item{it}, it.Others...)
	items = items[:min(len(items), summarizeAtOnce)]
	texts := make([]string, len(items))
	problems := make([]error, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Go(func() { texts[i], problems[i] = s.fullText(ctx, it) })
	}
	wg.Wait()

	var articles []summary.Article
	var read, missing []string
	for i, it := range items {
		if problems[i] != nil {
			slog.Info("reading article", "url", it.URL, "error", problems[i])
			missing = append(missing, it.FeedTitle)
			continue
		}
		read = append(read, it.FeedTitle)
		articles = append(articles, summary.Article{Source: it.FeedTitle, Title: it.Title, Text: texts[i]})
	}
	if len(articles) == 0 {
		// Never summarize a teaser: that would only look like a summary.
		return &summary.Error{Message: "Could not get the full text from " + joinNames(missing) + ", so there is nothing to summarize.",
			Err: errors.Join(problems...)}
	}
	created := time.Now()
	text, err := summary.Summarize(ctx, s.model, articles)
	if err != nil {
		return err
	}
	return s.store.SaveSummary(ctx, id, store.Summary{
		Text: text, Sources: joinNames(read), Missing: joinNames(missing), Model: s.model.Name(), Created: created,
	})
}

// fullText returns the text of an article, from its website unless the feed
// has all of it. A website is asked once, or again later if that failed.
func (s *server) fullText(ctx context.Context, it store.Item) (string, error) {
	if text := filter.StripHTML(it.Content); len(strings.Fields(text)) >= fullText {
		return text, nil
	}
	if it.URL == "" {
		return "", errors.New("the article has no link")
	}
	errUnavailable := errors.New("the text could not be read recently")
	text, err, _ := s.articles.Do(strconv.FormatInt(it.ID, 10), func() (any, error) {
		text, fetched, err := s.store.ArticleText(ctx, it.ID)
		if err != nil || text != "" {
			return text, err
		}
		if time.Since(fetched) < articleRetry {
			return "", errUnavailable
		}
		// Finish even if this visitor leaves: others may be waiting.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), articlePatience)
		defer cancel()
		text, err = s.article(ctx, it.URL)
		return text, errors.Join(err, s.store.SaveArticleText(ctx, it.ID, text, time.Now()))
	})
	return text.(string), err
}

func joinNames(names []string) string {
	var out []string
	for _, n := range names {
		if n = cmp.Or(n, "the website"); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return strings.Join(out, ", ")
}

// summaryHTML formats the model's plain text: paragraphs and lists.
func summaryHTML(text string) template.HTML {
	var b strings.Builder
	list := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		point, isPoint := strings.CutPrefix(line, summaryListStart)
		if isPoint != list {
			if list = isPoint; list {
				b.WriteString("<ul>")
			} else {
				b.WriteString("</ul>")
			}
		}
		if isPoint {
			b.WriteString("<li>" + template.HTMLEscapeString(point) + "</li>")
		} else {
			b.WriteString("<p>" + template.HTMLEscapeString(line) + "</p>")
		}
	}
	if list {
		b.WriteString("</ul>")
	}
	return template.HTML(b.String())
}
