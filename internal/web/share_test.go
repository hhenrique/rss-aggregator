package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rss-aggregator/internal/store"
)

func TestShare(t *testing.T) {
	s, p := setup(t)
	now := time.Now()
	if err := s.AddFeed(t.Context(), "https://a.com/feed", "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFetched(t.Context(), 1, store.Fetched{Title: "A", Items: []store.Item{{GUID: "1", Title: "x", URL: "https://a.com/1"}}}, now, now); err != nil {
		t.Fatal(err)
	}
	fetches, fail := 0, true
	h := (&server{store: s, poller: p, password: "secret", article: func(context.Context, string) (string, error) {
		fetches++
		if fail {
			return "", errors.New("503")
		}
		return "One <b>.\n\nTwo.", nil
	}}).handler()
	get := func(target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", target, nil))
		return w
	}
	share := func(id int, at time.Time, login bool) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), "POST", fmt.Sprintf("/items/%d/share?at=%d", id, at.UnixMilli()), nil)
		if login {
			r.SetBasicAuth("x", "secret")
		}
		h.ServeHTTP(w, r)
		return w.Code
	}
	if w := get("/summarize/1"); w.Code != http.StatusNotFound {
		t.Errorf("nothing shared: %d", w.Code)
	}
	if code := share(1, now, false); code == http.StatusNoContent || get("/summarize/1").Code != http.StatusNotFound {
		t.Errorf("shared without a login: %d", code)
	}
	if code := share(1, now.Add(-2*shareTTL), true); code != http.StatusNoContent || get("/summarize/1").Code != http.StatusNotFound {
		t.Errorf("shared long ago: %d", code)
	}
	share(1, now, true)
	share(2, now.Add(-time.Minute), true) // chosen earlier, arrives later
	for range 2 {
		if w := get("/summarize/1"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "not available") || fetches != 1 {
			t.Errorf("site is down: %d after %d fetches: %s", w.Code, fetches, w.Body)
		}
	}
	fail = false
	if err := s.SaveArticleText(t.Context(), 1, "", now.Add(-time.Hour)); err != nil { // older, so without effect
		t.Fatal(err)
	}
	if get("/summarize/1"); fetches != 1 {
		t.Errorf("asked again too soon")
	}
	if err := s.SaveArticleText(t.Context(), 1, "One <b>.\n\nTwo.", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if w := get("/summarize/1"); !strings.Contains(w.Body.String(), "<p>One &lt;b&gt;.</p>\n<p>Two.</p>") || fetches != 1 {
		t.Errorf("%d fetches: %s", fetches, w.Body)
	}
	if w := get("/summarize/2"); w.Code != http.StatusNotFound {
		t.Errorf("a story that is not shared: %d", w.Code)
	}
	if share(2, time.Now(), true); get("/summarize/1").Code != http.StatusNotFound {
		t.Error("the previous story is still public")
	}
	if w := get("/items/1"); w.Code == http.StatusOK {
		t.Error("the reader is open without a login")
	}
}
