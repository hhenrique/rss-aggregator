package filter

import "testing"

func TestCheck(t *testing.T) {
	sports := Rule{Action: Block, Field: "topic", Kind: "words", Pattern: "sport, sports, f1"}
	only := Rule{FeedID: 1, Action: Only, Field: "title", Kind: "words", Pattern: "go, café"}
	tests := []struct {
		name  string
		rules []Rule
		item  Item
		hide  bool
	}{
		{"category", []Rule{sports}, Item{Categories: []string{"World", "Sports"}}, true},
		{"link section", []Rule{sports}, Item{URL: "https://x.com/sport/tennis/123"}, true},
		{"headline slug is not a topic", []Rule{sports}, Item{URL: "https://x.com/news/sport-of-kings"}, false},
		{"whole words only", []Rule{sports}, Item{Categories: []string{"Transport"}}, false},
		{"title is not a topic", []Rule{sports}, Item{Title: "Sports economics"}, false},
		{"only: match", []Rule{only}, Item{FeedID: 1, Title: "Why Go?"}, false},
		{"only: unicode match", []Rule{only}, Item{FeedID: 1, Title: "Best CAFÉ"}, false},
		{"only: no match", []Rule{only}, Item{FeedID: 1, Title: "Rust"}, true},
		{"only: other feed", []Rule{only}, Item{FeedID: 2, Title: "Rust"}, false},
		{"block beats only", []Rule{only, sports}, Item{FeedID: 1, Title: "Go", Categories: []string{"F1"}}, true},
		{"markup is not content", []Rule{{Action: Block, Field: "content", Kind: "words", Pattern: "sport"}},
			Item{Content: `<a href="/sport/">hello</a>`}, false},
		{"regex", []Rule{{Action: Block, Field: "title", Kind: "regex", Pattern: `^\d+ best`}}, Item{Title: "10 Best Phones"}, true},
	}
	for _, tt := range tests {
		set, err := Compile(tt.rules)
		if err != nil {
			t.Fatal(err)
		}
		if got := set.Check(tt.item); (got != "") != tt.hide {
			t.Errorf("%s: Check = %q, want hidden = %v", tt.name, got, tt.hide)
		}
	}
}

func TestCompileRejects(t *testing.T) {
	for _, r := range []Rule{
		{Action: "x", Field: "title", Kind: "words", Pattern: "a"},
		{Action: Block, Field: "title", Kind: "words", Pattern: " , "},
		{Action: Block, Field: "title", Kind: "regex", Pattern: "("},
	} {
		if _, err := Compile([]Rule{r}); err == nil {
			t.Errorf("Compile(%v) succeeded", r)
		}
	}
}
