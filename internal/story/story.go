// Package story groups articles from different feeds that cover the same
// event, by comparing the words in their headlines and opening sentences.
package story

import (
	"math"
	"strings"
	"time"
	"unicode"

	"rss-aggregator/internal/filter"
)

const (
	// Window is the longest time between two articles of one story.
	Window = 72 * time.Hour

	// minSimilarity was tuned on real news feeds. At 0.20, different events
	// on one topic start to merge, which is worse than missing a match.
	minSimilarity  = 0.25
	minSharedWords = 3
	maxBodyWords   = 60 // the lead says what the story is; the rest is noise
	titleWeight    = 2
)

// Doc is an article to group. Story is 0 if it has no story yet.
type Doc struct {
	ID        int64
	FeedID    int64
	Story     int64
	Published time.Time
	Title     string
	Content   string // HTML
}

type vector map[string]float64

type group struct {
	id      int64
	members []int // indexes into docs
}

// Assign returns the story of every doc that has none. Docs must be in order
// of arrival. Existing stories only ever grow, so what the user has already
// seen does not get rearranged.
//
// A story holds at most one article per feed. That stops a running topic from
// chaining into one ever-growing story.
func Assign(docs []Doc) map[int64]int64 {
	vectors := vectorize(docs)
	var groups []*group
	byID := map[int64]*group{}
	add := func(story int64, i int) {
		g := byID[story]
		if g == nil {
			g = &group{id: story}
			byID[story] = g
			groups = append(groups, g)
		}
		g.members = append(g.members, i)
	}
	for i, d := range docs {
		if d.Story != 0 {
			add(d.Story, i)
		}
	}
	out := map[int64]int64{}
	for i, d := range docs {
		if d.Story != 0 {
			continue
		}
		best, bestScore := d.ID, 0.0
		for _, g := range groups {
			if score := similarity(docs, vectors, g, i); score >= minSimilarity && score > bestScore {
				best, bestScore = g.id, score
			}
		}
		add(best, i)
		out[d.ID] = best
	}
	return out
}

// similarity is the mean similarity of doc i to the members of g, or 0 if it
// cannot join.
func similarity(docs []Doc, vectors []vector, g *group, i int) float64 {
	for _, m := range g.members {
		if docs[m].FeedID == docs[i].FeedID || docs[m].Published.Sub(docs[i].Published).Abs() > Window {
			return 0
		}
	}
	sum := 0.0
	for _, m := range g.members {
		sum += cosine(vectors[i], vectors[m])
	}
	return sum / float64(len(g.members))
}

func cosine(a, b vector) float64 {
	if len(b) < len(a) {
		a, b = b, a
	}
	sum, shared := 0.0, 0
	for w, x := range a {
		if y, ok := b[w]; ok {
			sum += x * y
			shared++
		}
	}
	if shared < minSharedWords {
		return 0
	}
	return sum
}

// vectorize weighs words by TF-IDF: words that few articles use count most.
func vectorize(docs []Doc) []vector {
	out := make([]vector, len(docs))
	df := map[string]int{}
	for i, d := range docs {
		v := vector{}
		for _, w := range words(d.Title) {
			v[w] += titleWeight
		}
		body := words(filter.StripHTML(d.Content))
		for _, w := range body[:min(len(body), maxBodyWords)] {
			v[w]++
		}
		for w := range v {
			df[w]++
		}
		out[i] = v
	}
	for _, v := range out {
		norm := 0.0
		for w, n := range v {
			x := (1 + math.Log(n)) * math.Log(1+float64(len(docs))/float64(df[w]))
			v[w] = x
			norm += x * x
		}
		norm = math.Sqrt(norm)
		for w := range v {
			v[w] /= norm
		}
	}
	return out
}

var stopWords = func() map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(`a an the and or but of in on at to for from by with as is are was were be been
		has have had it its this that these those he she they his her their we you i our your not no after over into
		about than more says said say new how why what who when where will would could can may up out amid first two
		year years people one also which while during before just some all us`) {
		out[w] = true
	}
	return out
}()

// words splits text into lowercase words, without common words and endings.
func words(s string) []string {
	s = strings.ToLower(strings.ReplaceAll(s, "’", "'"))
	var out []string
	for w := range strings.FieldsFuncSeq(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '\''
	}) {
		w = strings.ReplaceAll(strings.TrimSuffix(w, "'s"), "'", "")
		if len(w) < 2 || stopWords[w] {
			continue
		}
		for _, suffix := range []string{"ings", "ing", "ed", "es", "s"} {
			if stem, ok := strings.CutSuffix(w, suffix); ok && len(stem) >= 4 {
				w = stem
				break
			}
		}
		out = append(out, w)
	}
	return out
}
