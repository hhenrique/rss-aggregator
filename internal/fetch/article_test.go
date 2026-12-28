package fetch

import (
	"strings"
	"testing"
)

func TestArticleText(t *testing.T) {
	long := strings.Repeat("The council voted on the new bridge today. ", 15)
	page := `<html><body><nav><p>Menu ` + long + long + `</p></nav>
		<article><p>Related teaser</p></article>
		<article><script>var x = "<p>code</p>"</script><p>First   part.</p><div><p>` + long + `<b>Bold</b> end.</p></div><aside><p>Advert</p></aside></article>
		<footer><p>Imprint</p></footer></body></html>`
	got, err := articleText([]byte(page))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "First part.\n\nThe council") || !strings.HasSuffix(got, "Bold end.") {
		t.Errorf("got %q", got)
	}
	for _, bad := range []string{"Menu", "teaser", "code", "Advert", "Imprint"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q is in the text", bad)
		}
	}
	if got, err := articleText([]byte("<html><body><p>" + long + "</p></body></html>")); err != nil || !strings.HasPrefix(got, "The council") {
		t.Errorf("without article element: %q, %v", got, err)
	}
	if got, err := articleText([]byte("<html><body><p>Subscribe to read this.</p></body></html>")); err == nil {
		t.Errorf("teaser accepted: %q", got)
	}
	if _, err := Article(t.Context(), "http://127.0.0.1:1/"); err == nil || !strings.Contains(err.Error(), "public") {
		t.Errorf("local address: %v", err)
	}
}
