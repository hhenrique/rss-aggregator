package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// FeedsWithDueIcon lists feeds whose icon should be fetched. It waits for the
// first successful fetch, which tells the address of the site.
func (s *Store) FeedsWithDueIcon(ctx context.Context, now time.Time) ([]Feed, error) {
	return s.feeds(ctx, feedColumns+`, 0, 0, 0 FROM feeds f WHERE f.next_icon <= ? AND f.last_success > 0`, now.Unix())
}

// SaveIcon stores a feed's icon. A nil icon keeps the previous one.
func (s *Store) SaveIcon(ctx context.Context, id int64, icon []byte, contentType string, next time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if icon != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE feeds SET icon = ?1, icon_type = ?2, icon_version = icon_version + 1
				WHERE id = ?3 AND icon IS NOT ?1`, icon, contentType, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET next_icon = ? WHERE id = ?`, next.Unix(), id)
		return err
	})
}

// Icon returns a feed's icon, or nil if it has none.
func (s *Store) Icon(ctx context.Context, id int64) (icon []byte, contentType string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT icon, icon_type FROM feeds WHERE id = ?`, id).Scan(&icon, &contentType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return icon, contentType, err
}

func (s *Store) SetLabel(ctx context.Context, id int64, label string) error {
	return s.exec(ctx, `UPDATE feeds SET label = ? WHERE id = ?`, label, id)
}

// MoveFeed moves a feed one place earlier or later in the bar.
func (s *Store) MoveFeed(ctx context.Context, id int64, earlier bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		ids, err := feedOrder(ctx, tx)
		if err != nil {
			return err
		}
		from := slices.Index(ids, id)
		to := from + 1
		if earlier {
			to = from - 1
		}
		if from < 0 || to < 0 || to >= len(ids) {
			return nil
		}
		ids[from], ids[to] = ids[to], ids[from]
		for position, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE feeds SET position = ? WHERE id = ?`, position+1, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func feedOrder(ctx context.Context, tx *sql.Tx) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM feeds ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
