package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rss-aggregator/internal/store"
	"rss-aggregator/internal/summary"
)

type fakeModel struct {
	calls atomic.Int32
	text  atomic.Pointer[string] // the last request
	err   error
}

func (*fakeModel) Name() string { return "fake-1" }

func (m *fakeModel) Complete(_ context.Context, _, text string) (string, error) {
	m.calls.Add(1)
	m.text.Store(&text)
	time.Sleep(50 * time.Millisecond) // so that requests overlap
	return "Core <script>.\n\n- One\n- Two\n\nThey differ.", m.err
}

func TestSummarize(t *testing.T) {
	s, p := setup(t)
	now := time.Now()
	for i, name := range []string{"A", "B"} {
		if err := s.AddFeed(t.Context(), "https://"+name+".com/feed", name); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveFetched(t.Context(), int64(i+1), store.Fetched{Title: name, Items: []store.Item{{
			GUID: "1", Title: "Lawmakers warn president over Cuba strike plan " + name, URL: "https://" + name + ".com/1",
			Content: "Lawmakers warned the president on Sunday about a strike on Cuba."}}}, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GroupStories(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if it, _, err := s.Item(t.Context(), 1); err != nil || len(it.Others) != 1 {
		t.Fatalf("not grouped: %v, %v", it.Others, err)
	}

	model := &fakeModel{}
	refuse := map[string]bool{"https://B.com/1": true}
	srv := &server{store: s, poller: p, model: model, article: func(_ context.Context, url string) (string, error) {
		if refuse[url] {
			return "", errors.New("403")
		}
		return "Full text of " + url, nil
	}}
	h := srv.handler()
	do := func(ctx context.Context, method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, target, nil))
		return w
	}

	if body := do(t.Context(), "GET", "/items/1").Body.String(); !strings.Contains(body, `data-act="summary">Summarize<`) || model.calls.Load() != 0 {
		t.Errorf("before: %d calls, %s", model.calls.Load(), body)
	}
	// Two devices ask at once, and one gives up.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	var wg sync.WaitGroup
	wg.Go(func() { do(gone, "POST", "/items/1/summary") })
	wg.Go(func() { do(t.Context(), "POST", "/items/1/summary") })
	wg.Wait()
	w := do(t.Context(), "POST", "/items/1/summary")
	body := w.Body.String()
	if w.Code != http.StatusOK || model.calls.Load() != 1 {
		t.Errorf("status %d after %d calls", w.Code, model.calls.Load())
	}
	for _, want := range []string{"<p>Core &lt;script&gt;.</p><ul><li>One</li><li>Two</li></ul><p>They differ.</p>", "fake-1", "from A.", "Could not read B."} {
		if !strings.Contains(body, want) {
			t.Errorf("%q is missing in %s", want, body)
		}
	}
	if text := *model.text.Load(); !strings.Contains(text, "Full text of https://A.com/1") || strings.Contains(text, "Outlet: B") {
		t.Errorf("model got %q", text)
	}
	// The rest of the story shows it too, also in the download for offline.
	if body := do(t.Context(), "GET", "/stories?ids=2").Body.String(); !strings.Contains(body, "They differ.") {
		t.Errorf("other item: %s", body)
	}

	clear(refuse)
	if err := s.SaveArticleText(t.Context(), 2, "Full text, later", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if do(t.Context(), "POST", "/items/1/summary?again=1"); model.calls.Load() != 2 {
		t.Errorf("again: %d calls", model.calls.Load())
	}
	if body := do(t.Context(), "GET", "/items/1").Body.String(); strings.Contains(body, "Could not read") {
		t.Error("the old summary is still shown")
	}
	// Nothing to read, nothing to summarize.
	if err := s.SaveFetched(t.Context(), 1, store.Fetched{Title: "A", Items: []store.Item{{GUID: "2", Title: "Unrelated", URL: "https://A.com/2"}}}, now, now); err != nil {
		t.Fatal(err)
	}
	refuse["https://A.com/2"] = true
	if w := do(t.Context(), "POST", "/items/3/summary"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "full text") || model.calls.Load() != 2 {
		t.Errorf("no text: %d %s", w.Code, w.Body)
	}
	clear(refuse)
	// Failures keep the old summary.
	model.err = &summary.Error{Message: "No credit."}
	if w := do(t.Context(), "POST", "/items/1/summary?again=1"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "No credit.") {
		t.Errorf("model failure: %d %s", w.Code, w.Body)
	}
	if body := do(t.Context(), "GET", "/items/1").Body.String(); !strings.Contains(body, "They differ.") {
		t.Error("the summary is gone")
	}
	if err := s.SaveSummary(t.Context(), 1, store.Summary{Text: "stale", Created: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if it, _, _ := s.Item(t.Context(), 1); it.Summary == nil || it.Summary.Text == "stale" {
		t.Error("an older summary replaced a newer one")
	}
	if err := s.DeleteFeed(t.Context(), 1); err != nil {
		t.Errorf("deleting a feed with a summary: %v", err)
	}
	if w := httptest.NewRecorder(); true {
		Handler(s, p, "", nil, false).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "POST", "/items/2/summary", nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("without a model: %d", w.Code)
		}
	}
}
