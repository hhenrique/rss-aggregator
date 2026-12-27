package story

import (
	"fmt"
	"testing"
	"time"
)

func TestAssign(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	doc := func(id, feed int64, title, content string) Doc {
		return Doc{ID: id, FeedID: feed, Published: now, Title: title, Content: content}
	}
	docs := []Doc{
		doc(1, 1, "Lawmakers Warn Trump Against Military Action in Cuba", "Democrats and some Republicans say Cuba poses no immediate threat."),
		doc(2, 1, "Stormy weather disrupts holiday travel", "Ferries were cancelled in high winds."),
		doc(3, 2, "Lawmakers warn Trump not to attack Cuba as US flexes its muscle", "<p>Members of Congress from both parties urged restraint on Cuba.</p>"),
		doc(4, 2, "Bakery wins prize for sourdough", "The judges praised the crust."),
		doc(5, 1, "Lawmakers warn Trump again on Cuba military action", "A second letter on Cuba."), // same feed as 1
		doc(6, 3, "Lawmakers warn Trump against Cuba military action", "An old report."),            // too old
		doc(7, 3, "", ""),
	}
	docs[5].Published = now.Add(-Window - time.Hour)
	// Unrelated articles, so that the words above are as rare as in real feeds.
	for i := range int64(30) {
		docs = append(docs, doc(100+i, 1, fmt.Sprintf("alpha%d beta%d gamma%d", i, i, i), ""))
	}
	got := Assign(docs)
	want := map[int64]int64{1: 1, 2: 2, 3: 1, 4: 4, 5: 5, 6: 6, 7: 7}
	for id, story := range want {
		if got[id] != story {
			t.Errorf("article %d is in story %d, want %d", id, got[id], story)
		}
	}

	// Later runs leave assigned articles alone, even ones split off by hand.
	docs[0].Story, docs[2].Story = 1, -3
	got = Assign(docs[:3])
	if len(got) != 1 || got[2] != 2 {
		t.Errorf("second run = %v", got)
	}
}
