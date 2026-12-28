package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Views of the kept items.
const (
	Unread  = "unread"
	Starred = "starred"
	All     = "all"
)

// Cursor is a position in a list ordered newest first.
type Cursor struct{ SortAt, ID int64 }

// Query selects items. Zero fields do not restrict the result.
type Query struct {
	Status string
	View   string
	FeedID int64
	Before Cursor // only items after this position, that is, older ones
	Limit  int
}

const itemColumns = `SELECT i.id, i.feed_id, f.url, COALESCE(NULLIF(f.title, ''), f.url), i.guid, i.url, i.title, i.author,
	i.content, i.categories, i.published, i.updated, i.status, i.reason, i.read_at > 0, i.starred, i.sort_at,
	COALESCE(o.title, ''), COALESCE(NULLIF(g.title, ''), g.url, '')
	FROM items i JOIN feeds f ON f.id = i.feed_id
	LEFT JOIN items o ON o.id = i.dup_of LEFT JOIN feeds g ON g.id = o.feed_id `

// Items lists items, newest first.
func (s *Store) Items(ctx context.Context, q Query) ([]Item, error) {
	return s.items(ctx, itemColumns+`WHERE (?1 = '' OR i.status = ?1) AND (?2 = 0 OR i.feed_id = ?2)
		AND (?3 <> 'unread' OR i.read_at = 0) AND (?3 <> 'starred' OR i.starred)
		AND (?5 = 0 OR (i.sort_at, i.id) < (?4, ?5))
		ORDER BY i.sort_at DESC, i.id DESC LIMIT ?6`, q.Status, q.FeedID, q.View, q.Before.SortAt, q.Before.ID, q.Limit)
}

// Item returns one item, or false if there is none with this ID.
func (s *Store) Item(ctx context.Context, id int64) (Item, bool, error) {
	items, err := s.items(ctx, itemColumns+`WHERE i.id = ?`, id)
	if err != nil || len(items) == 0 {
		return Item{}, false, err
	}
	if items[0].Others, err = s.others(ctx, id); err != nil {
		return Item{}, false, err
	}
	items[0].Summary, err = s.summary(ctx, id)
	return items[0], true, err
}

func (s *Store) items(ctx context.Context, query string, args ...any) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		var categories string
		var published, updated int64
		if err := rows.Scan(&it.ID, &it.FeedID, &it.FeedURL, &it.FeedTitle, &it.GUID, &it.URL, &it.Title, &it.Author, &it.Content,
			&categories, &published, &updated, &it.Status, &it.Reason, &it.Read, &it.Starred, &it.Cursor.SortAt, &it.DupTitle, &it.DupFeed); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(categories), &it.Categories); err != nil {
			return nil, err
		}
		it.Cursor.ID = it.ID
		it.Published, it.Updated = fromUnix(published), fromUnix(updated)
		out = append(out, it)
	}
	return out, rows.Err()
}

// Counts are totals for the tabs. Kept items are counted by story.
type Counts struct {
	Unread, Starred, All, Filtered, Duplicate int
	MaxID                                     int64 // the newest item there is
}

// Counts counts items of one feed, or of all if feedID is 0.
func (s *Store) Counts(ctx context.Context, feedID int64) (Counts, error) {
	var c Counts
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT CASE WHEN i.status = 'kept' AND i.read_at = 0 THEN `+storyKey+` END),
		COUNT(DISTINCT CASE WHEN i.status = 'kept' AND i.starred THEN `+storyKey+` END),
		COUNT(DISTINCT CASE WHEN i.status = 'kept' THEN `+storyKey+` END),
		COUNT(CASE WHEN i.status = 'filtered' THEN 1 END), COUNT(CASE WHEN i.status = 'duplicate' THEN 1 END), COALESCE(MAX(i.id), 0)
		FROM items i WHERE ?1 = 0 OR i.feed_id = ?1`, feedID).Scan(&c.Unread, &c.Starred, &c.All, &c.Filtered, &c.Duplicate, &c.MaxID)
	return c, err
}

// CountNew counts unread stories with items that arrived after the given one.
func (s *Store) CountNew(ctx context.Context, feedID, after int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT `+storyKey+`) FROM items i
		WHERE i.status = 'kept' AND i.read_at = 0 AND i.id > ?2 AND (?1 = 0 OR i.feed_id = ?1)`, feedID, after).Scan(&n)
	return n, err
}

// MarkRead marks the given items read. It takes the items that were shown, not
// a story, so that one arriving at the same moment stays unread.
//
// Like the functions below, it takes the time the user made the change, and
// leaves items alone that were changed after that.
func (s *Store) MarkRead(ctx context.Context, at time.Time, ids ...int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE items SET read_at = ?1, read_changed = ?2 WHERE id = ?3 AND read_changed <= ?2`,
				at.Unix(), at.UnixMilli(), id); err != nil {
				return err
			}
		}
		return nil
	})
}

// MarkUnread marks the whole story of an item unread.
func (s *Store) MarkUnread(ctx context.Context, at time.Time, id int64) error {
	return s.exec(ctx, `UPDATE items SET read_at = 0, read_changed = ?2 WHERE `+sameStory+` AND read_changed <= ?2`, id, at.UnixMilli())
}

// SetStarred stars or unstars the whole story of an item.
func (s *Store) SetStarred(ctx context.Context, at time.Time, id int64, starred bool) error {
	return s.exec(ctx, `UPDATE items SET starred = ?2, starred_changed = ?3 WHERE `+sameStory+` AND starred_changed <= ?3`, id, starred, at.UnixMilli())
}

// MarkAllRead marks kept items up to maxID as read. Items that arrived after
// the user loaded the list have higher IDs and stay unread.
func (s *Store) MarkAllRead(ctx context.Context, feedID, maxID int64, now time.Time) error {
	return s.exec(ctx, `UPDATE items SET read_at = ?1, read_changed = ?4 WHERE status = 'kept' AND read_at = 0 AND id <= ?2 AND (?3 = 0 OR feed_id = ?3)`,
		now.Unix(), maxID, feedID, now.UnixMilli())
}

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
}

// --- Sessions ---

func (s *Store) AddSession(ctx context.Context, key string, now, expires time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, now.Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO sessions (key, expires) VALUES (?, ?)`, key, expires.Unix())
		return err
	})
}

func (s *Store) SessionValid(ctx context.Context, key string, now time.Time) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE key = ? AND expires > ?)`, key, now.Unix()).Scan(&ok)
	return ok, err
}

func (s *Store) DeleteSession(ctx context.Context, key string) error {
	return s.exec(ctx, `DELETE FROM sessions WHERE key = ?`, key)
}
