package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Summary is a generated summary of a story.
type Summary struct {
	Text    string
	Sources string // the outlets whose articles were read
	Missing string // the outlets whose articles could not be read
	Model   string
	Created time.Time
}

// SaveSummary stores the summary of an item's story. A newer one stays.
func (s *Store) SaveSummary(ctx context.Context, id int64, m Summary) error {
	// The item may have been deleted while the summary was written.
	return s.exec(ctx, `INSERT INTO summaries (item_id, text, sources, missing, model, created)
		SELECT id, ?2, ?3, ?4, ?5, ?6 FROM items WHERE id = ?1
		ON CONFLICT (item_id) DO UPDATE SET text = excluded.text, sources = excluded.sources, missing = excluded.missing,
			model = excluded.model, created = excluded.created WHERE excluded.created >= summaries.created`,
		id, m.Text, m.Sources, m.Missing, m.Model, m.Created.UnixMilli())
}

// summary returns the newest summary of an item's story, or nil. The story may
// have been summarized when another item represented it.
func (s *Store) summary(ctx context.Context, id int64) (*Summary, error) {
	var m Summary
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT text, sources, missing, model, created FROM summaries
		WHERE item_id IN (SELECT id FROM items WHERE `+sameStory+`) ORDER BY created DESC LIMIT 1`, id).
		Scan(&m.Text, &m.Sources, &m.Missing, &m.Model, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	m.Created = time.UnixMilli(created)
	return &m, err
}

// ArticleText returns the text an item's website had, "" if there is none, and
// when it was fetched.
func (s *Store) ArticleText(ctx context.Context, id int64) (text string, fetched time.Time, err error) {
	var at int64
	err = s.db.QueryRowContext(ctx, `SELECT text, fetched FROM article_texts WHERE item_id = ?`, id).Scan(&text, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil
	}
	return text, fromUnix(at), err
}

// SaveArticleText stores the result of fetching an article, "" if it failed.
// A failure does not replace a text.
func (s *Store) SaveArticleText(ctx context.Context, id int64, text string, fetched time.Time) error {
	return s.exec(ctx, `INSERT INTO article_texts (item_id, text, fetched) SELECT id, ?2, ?3 FROM items WHERE id = ?1
		ON CONFLICT (item_id) DO UPDATE SET text = excluded.text, fetched = excluded.fetched
		WHERE excluded.fetched >= article_texts.fetched AND (excluded.text <> '' OR article_texts.text = '')`, id, text, fetched.Unix())
}
