package store

import (
	"context"
	"database/sql"
	"time"

	"rss-aggregator/internal/story"
)

// storyWindow is how far back articles are compared, and used to learn which
// words are common.
const storyWindow = 14 * 24 * time.Hour

// storyKey identifies the story of an item. Items that were not grouped yet
// are a story of their own.
const storyKey = `(CASE WHEN i.story = 0 THEN i.id ELSE i.story END)`

// sameStory selects the kept items in the story of the item ?1, and that item.
const sameStory = `(id = ?1 OR status = 'kept' AND story <> 0 AND story = (SELECT story FROM items WHERE id = ?1 AND status = 'kept'))`

// GroupStories assigns new kept items to stories.
func (s *Store) GroupStories(ctx context.Context, now time.Time) error {
	const isNew = `status = 'kept' AND story = 0`
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items WHERE `+isNew+`)`).Scan(&pending); err != nil || !pending {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		docs, err := storyDocs(ctx, tx, now.Add(-storyWindow))
		if err != nil {
			return err
		}
		for id, key := range story.Assign(docs) {
			if _, err := tx.ExecContext(ctx, `UPDATE items SET story = ? WHERE id = ?`, key, id); err != nil {
				return err
			}
		}
		// The rest is too old to compare.
		_, err = tx.ExecContext(ctx, `UPDATE items SET story = id WHERE `+isNew)
		return err
	})
}

func storyDocs(ctx context.Context, tx *sql.Tx, since time.Time) ([]story.Doc, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, feed_id, story, published, title, content FROM items
		WHERE status = 'kept' AND sort_at >= ? ORDER BY id`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []story.Doc
	for rows.Next() {
		var d story.Doc
		var published int64
		if err := rows.Scan(&d.ID, &d.FeedID, &d.Story, &published, &d.Title, &d.Content); err != nil {
			return nil, err
		}
		d.Published = fromUnix(published)
		out = append(out, d)
	}
	return out, rows.Err()
}

// stories is a common table expression with the newest matching item of each
// story: ?1 is the feed or 0, ?2 the view.
const stories = `WITH matching AS (
		SELECT i.id, i.sort_at, ROW_NUMBER() OVER (PARTITION BY ` + storyKey + ` ORDER BY i.sort_at DESC, i.id DESC) AS place
		FROM items i WHERE i.status = 'kept' AND (?1 = 0 OR i.feed_id = ?1)
			AND (?2 <> 'unread' OR i.read_at = 0) AND (?2 <> 'starred' OR i.starred)
	), stories AS (SELECT id, sort_at FROM matching WHERE place = 1) `

// Stories lists stories, newest first. Each is represented by its newest item
// that matches the query, with the other kept items in Others.
func (s *Store) Stories(ctx context.Context, q Query) ([]Item, error) {
	items, err := s.items(ctx, stories+itemColumns+`JOIN stories s ON s.id = i.id
		WHERE ?4 = 0 OR (s.sort_at, s.id) < (?3, ?4) ORDER BY s.sort_at DESC, s.id DESC LIMIT ?5`,
		q.FeedID, q.View, q.Before.SortAt, q.Before.ID, q.Limit)
	if err != nil {
		return nil, err
	}
	for n := range items {
		if items[n].Others, err = s.others(ctx, items[n].ID); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (s *Store) others(ctx context.Context, id int64) ([]Item, error) {
	return s.items(ctx, itemColumns+`WHERE i.id <> ?1 AND i.id IN (SELECT id FROM items WHERE `+sameStory+`)
		ORDER BY i.sort_at DESC, i.id DESC`, id)
}

// SplitStory takes an item out of its story for good.
func (s *Store) SplitStory(ctx context.Context, id int64) error {
	// The other items may use this item's ID as their story, so its own new
	// story needs a different number. Negative ones are never used otherwise.
	return s.exec(ctx, `UPDATE items SET story = -id WHERE id = ?`, id)
}
