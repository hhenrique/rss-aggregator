// Package store persists feeds, items and rules in SQLite, and classifies
// items as kept, filtered or duplicate as they arrive.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"rss-aggregator/internal/dedup"
	"rss-aggregator/internal/filter"
)

const schema = `
CREATE TABLE IF NOT EXISTS feeds (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	url           TEXT NOT NULL UNIQUE,
	title         TEXT NOT NULL DEFAULT '',
	site_url      TEXT NOT NULL DEFAULT '',
	etag          TEXT NOT NULL DEFAULT '',
	last_modified TEXT NOT NULL DEFAULT '',
	last_success  INTEGER NOT NULL DEFAULT 0,
	next_fetch    INTEGER NOT NULL DEFAULT 0,
	error         TEXT NOT NULL DEFAULT '',
	error_count   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS items (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	feed_id     INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	guid        TEXT NOT NULL,
	url         TEXT NOT NULL,
	title       TEXT NOT NULL,
	author      TEXT NOT NULL,
	content     TEXT NOT NULL,
	categories  TEXT NOT NULL,
	published   INTEGER NOT NULL,
	updated     INTEGER NOT NULL, -- as claimed by the feed; 0 if it claims nothing
	sort_at     INTEGER NOT NULL,
	last_seen   INTEGER NOT NULL,
	url_key     TEXT NOT NULL,
	title_key   TEXT NOT NULL,
	title_short TEXT NOT NULL,
	status      TEXT NOT NULL DEFAULT 'pending',
	reason      TEXT NOT NULL DEFAULT '',
	dup_of      INTEGER REFERENCES items(id) ON DELETE SET NULL,
	UNIQUE (feed_id, guid)
);
CREATE INDEX IF NOT EXISTS items_status ON items(status, sort_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS items_url_key ON items(url_key);
CREATE INDEX IF NOT EXISTS items_title_key ON items(title_key);
CREATE INDEX IF NOT EXISTS items_title_short ON items(title_short);
CREATE INDEX IF NOT EXISTS items_dup_of ON items(dup_of);
CREATE INDEX IF NOT EXISTS items_seen ON items(feed_id, last_seen);
CREATE TABLE IF NOT EXISTS rules (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	feed_id INTEGER REFERENCES feeds(id) ON DELETE CASCADE,
	action  TEXT NOT NULL,
	field   TEXT NOT NULL,
	kind    TEXT NOT NULL,
	pattern TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	key     TEXT PRIMARY KEY,
	expires INTEGER NOT NULL
);`

// migrations bring older databases up to date. PRAGMA user_version counts the
// ones already applied: only ever append.
var migrations = []string{
	`ALTER TABLE items ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE items ADD COLUMN saved INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE items ADD COLUMN story INTEGER NOT NULL DEFAULT 0; -- 0: not grouped yet
	 CREATE INDEX items_story ON items(story);`,
	`DROP TABLE IF EXISTS settings; -- held the token of the former private feed link`,
	`ALTER TABLE feeds ADD COLUMN label TEXT NOT NULL DEFAULT ''; -- short name chosen by the user
	 ALTER TABLE feeds ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE feeds ADD COLUMN icon BLOB;
	 ALTER TABLE feeds ADD COLUMN icon_type TEXT NOT NULL DEFAULT '';
	 ALTER TABLE feeds ADD COLUMN icon_version INTEGER NOT NULL DEFAULT 0; -- 0: no icon
	 ALTER TABLE feeds ADD COLUMN next_icon INTEGER NOT NULL DEFAULT 0;
	 UPDATE feeds SET position = id;`,
	// When the user made the change, in Unix milliseconds. Devices that were
	// offline send changes late, and must not undo newer ones.
	`ALTER TABLE items ADD COLUMN read_changed INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE items ADD COLUMN saved_changed INTEGER NOT NULL DEFAULT 0;`,
	`CREATE TABLE summaries (
		item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
		text TEXT NOT NULL, sources TEXT NOT NULL, missing TEXT NOT NULL, model TEXT NOT NULL,
		created INTEGER NOT NULL -- Unix milliseconds
	 );`,
	`CREATE TABLE article_texts ( -- from the websites; empty if that failed
		item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
		text TEXT NOT NULL, fetched INTEGER NOT NULL
	 );`,
	`ALTER TABLE items RENAME COLUMN saved TO starred;
	 ALTER TABLE items RENAME COLUMN saved_changed TO starred_changed;`,
}

const (
	Kept      = "kept"
	Filtered  = "filtered"
	Duplicate = "duplicate"
)

var ErrFeedExists = errors.New("you are already subscribed to this feed")

type Feed struct {
	ID           int64
	URL          string
	Title        string
	SiteURL      string
	ETag         string
	LastModified string
	LastSuccess  time.Time
	Error        string
	ErrorCount   int
	Label        string // short name, if the user chose one
	IconVersion  int64  // 0 if there is no icon
	Kept         int
	Hidden       int
	Unread       int
}

// Name is the feed's title, or its URL until the first successful fetch.
func (f Feed) Name() string {
	if f.Title != "" {
		return f.Title
	}
	return f.URL
}

type Item struct {
	ID         int64
	FeedID     int64
	FeedURL    string
	FeedTitle  string
	GUID       string
	URL        string
	Title      string
	Author     string
	Content    string
	Categories []string
	Published  time.Time // zero if unknown
	Updated    time.Time // zero if unknown
	Status     string
	Reason     string
	Read       bool
	Starred    bool
	Cursor     Cursor
	DupTitle   string // title of the item this one duplicates
	DupFeed    string
	Others     []Item   // the rest of its story; only set by Stories and Item
	Summary    *Summary // of its story, if any; only set by Item
}

// Fetched is the result of successfully downloading a feed.
type Fetched struct {
	Title        string
	SiteURL      string
	ETag         string
	LastModified string
	Items        []Item // oldest first
}

type Store struct {
	db   *sql.DB
	lock *os.File
	// mu serializes write transactions, so a long reclassification makes other
	// writers wait instead of failing with SQLITE_BUSY.
	mu sync.Mutex
}

// Open opens the database, creating it if needed. A lock file keeps a second
// process from using the same database.
func Open(path string) (_ *Store, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("%s is in use by another process: %w", path, err)
	}
	dsn := (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: url.Values{
		"_pragma": {"busy_timeout(30000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"},
	}.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, lock: lock}
	if err := s.migrate(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

func (s *Store) migrate() error {
	return s.write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		var version int
		if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return errors.New("the database was created by a newer version of this program")
		}
		for _, m := range migrations[version:] {
			if _, err := tx.Exec(m); err != nil {
				return err
			}
		}
		_, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)))
		return err
	})
}

func (s *Store) Close() error {
	return errors.Join(s.db.Close(), s.lock.Close())
}

func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// --- Feeds ---

func (s *Store) AddFeed(ctx context.Context, feedURL, title string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO feeds (url, title, position)
			VALUES (?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM feeds)) ON CONFLICT (url) DO NOTHING`, feedURL, title)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrFeedExists
		}
		return nil
	})
}

// DeleteFeed removes a feed with its items and rules. Copies in other feeds
// that were hidden as duplicates of its items become visible.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id); err != nil {
			return err
		}
		return reclassify(ctx, tx)
	})
}

const feedColumns = `SELECT f.id, f.url, f.title, f.site_url, f.etag, f.last_modified, f.last_success, f.error, f.error_count,
	f.label, f.icon_version`

// Feeds lists all feeds in the order of the bar.
func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	return s.feeds(ctx, feedColumns+`, COUNT(CASE WHEN i.status = 'kept' THEN 1 END), COUNT(CASE WHEN i.status <> 'kept' THEN 1 END),
		COUNT(CASE WHEN i.status = 'kept' AND i.read_at = 0 THEN 1 END)
		FROM feeds f LEFT JOIN items i ON i.feed_id = f.id
		GROUP BY f.id ORDER BY f.position, f.id`)
}

func (s *Store) DueFeeds(ctx context.Context, now time.Time) ([]Feed, error) {
	return s.feeds(ctx, feedColumns+`, 0, 0, 0 FROM feeds f WHERE f.next_fetch <= ? ORDER BY f.next_fetch`, now.Unix())
}

func (s *Store) feeds(ctx context.Context, query string, args ...any) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		var f Feed
		var success int64
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.ETag, &f.LastModified, &success,
			&f.Error, &f.ErrorCount, &f.Label, &f.IconVersion, &f.Kept, &f.Hidden, &f.Unread); err != nil {
			return nil, err
		}
		f.LastSuccess = fromUnix(success)
		out = append(out, f)
	}
	return out, rows.Err()
}

// RefreshAll makes every feed due.
func (s *Store) RefreshAll(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET next_fetch = 0`)
		return err
	})
}

// RefreshOlder makes feeds due that were last checked before the given time.
// Failing feeds keep waiting, as their site may have asked for that.
func (s *Store) RefreshOlder(ctx context.Context, before time.Time) error {
	return s.exec(ctx, `UPDATE feeds SET next_fetch = 0 WHERE error_count = 0 AND last_success < ?`, before.Unix())
}

func (s *Store) SaveError(ctx context.Context, feedID int64, msg string, next time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET error = ?, error_count = error_count + 1, next_fetch = ? WHERE id = ?`,
			msg, next.Unix(), feedID)
		return err
	})
}

func (s *Store) SaveUnchanged(ctx context.Context, feedID int64, now, next time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET error = '', error_count = 0, last_success = ?, next_fetch = ? WHERE id = ?`,
			now.Unix(), next.Unix(), feedID)
		return err
	})
}

// SaveFetched stores a downloaded feed. The cache validators are saved in the
// same transaction as the items, so a failure cannot skip items for good.
func (s *Store) SaveFetched(ctx context.Context, feedID int64, f Fetched, now, next time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var firstFetch bool
		err := tx.QueryRowContext(ctx, `UPDATE feeds SET title = CASE WHEN ?1 <> '' THEN ?1 ELSE title END, site_url = ?2,
			etag = ?3, last_modified = ?4, next_fetch = ?5, error = '', error_count = 0
			WHERE id = ?6 RETURNING last_success = 0`,
			f.Title, f.SiteURL, f.ETag, f.LastModified, next.Unix(), feedID).Scan(&firstFetch)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // unsubscribed while the download was running
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE feeds SET last_success = ? WHERE id = ?`, now.Unix(), feedID); err != nil {
			return err
		}
		rules, err := loadRules(ctx, tx)
		if err != nil {
			return err
		}
		set, err := filter.Compile(rules)
		if err != nil {
			return err
		}
		for _, it := range f.Items {
			it.FeedID, it.FeedTitle = feedID, f.Title
			if err := saveItem(ctx, tx, set, it, firstFetch, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func saveItem(ctx context.Context, tx *sql.Tx, set *filter.Set, it Item, firstFetch bool, now time.Time) error {
	categories, err := json.Marshal(it.Categories)
	if err != nil {
		return err
	}
	urlKey := dedup.URLKey(it.URL)
	titleKey, titleShort := dedup.TitleKeys(it.Title, it.FeedTitle)

	var id, storedUpdated int64
	err = tx.QueryRowContext(ctx, `SELECT id, updated FROM items WHERE feed_id = ? AND guid = ?`, it.FeedID, it.GUID).Scan(&id, &storedUpdated)
	if err == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET last_seen = ? WHERE id = ?`, now.Unix(), id); err != nil {
			return err
		}
		// A stale mirror or cache may serve an older revision: never go back.
		if unix(it.Updated) < storedUpdated {
			return nil
		}
		// The status stays: the item may already be in the user's reader.
		_, err := tx.ExecContext(ctx, `UPDATE items SET url = ?, title = ?, author = ?, content = ?, categories = ?, updated = ?,
			url_key = ?, title_key = ?, title_short = ? WHERE id = ?`,
			it.URL, it.Title, it.Author, it.Content, string(categories), unix(it.Updated), urlKey, titleKey, titleShort, id)
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if it.Published.IsZero() || it.Published.After(now) {
		it.Published = now
	}
	// Order by arrival, so that late items still show up at the top of the
	// output. The backlog of a new feed is ordered by date instead, so that it
	// does not push everything else out.
	sortAt := now
	if firstFetch {
		sortAt = it.Published
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO items (feed_id, guid, url, title, author, content, categories, published, updated,
		sort_at, last_seen, url_key, title_key, title_short) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		it.FeedID, it.GUID, it.URL, it.Title, it.Author, it.Content, string(categories), unix(it.Published), unix(it.Updated),
		unix(sortAt), now.Unix(), urlKey, titleKey, titleShort)
	if err != nil {
		return err
	}
	if it.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	return classify(ctx, tx, set, it, dedup.Keys{
		FeedID: it.FeedID, Published: it.Published, URL: urlKey, Title: titleKey, TitleShort: titleShort,
	})
}

// --- Classification ---

// classify sets the status of a pending item. Filtered items take no part in
// de-duplication, so a rule for one feed cannot hide another feed's copy. The
// copy that arrived first stays visible: it may already be in the reader.
func classify(ctx context.Context, tx *sql.Tx, set *filter.Set, it Item, keys dedup.Keys) error {
	status, reason := Kept, set.Check(filter.Item{
		FeedID: it.FeedID, Title: it.Title, Content: it.Content, Author: it.Author, URL: it.URL, Categories: it.Categories,
	})
	var dupOf sql.NullInt64
	if reason != "" {
		status = Filtered
	} else {
		original, err := findOriginal(ctx, tx, it.ID, keys)
		if err != nil {
			return err
		}
		if original != 0 {
			status, dupOf = Duplicate, sql.NullInt64{Int64: original, Valid: true}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE items SET status = ?, reason = ?, dup_of = ? WHERE id = ?`, status, reason, dupOf, it.ID)
	return err
}

func findOriginal(ctx context.Context, tx *sql.Tx, id int64, keys dedup.Keys) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(dup_of, id), feed_id, published, url_key, title_key, title_short FROM items
		WHERE status IN ('kept', 'duplicate') AND id <> ?1 AND (
			(?2 <> '' AND url_key = ?2) OR
			(?3 <> '' AND (title_key = ?3 OR title_short = ?3)) OR
			(?4 <> '' AND title_key = ?4))
		ORDER BY id`, id, keys.URL, keys.Title, keys.TitleShort)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var original, published int64
		var k dedup.Keys
		if err := rows.Scan(&original, &k.FeedID, &published, &k.URL, &k.Title, &k.TitleShort); err != nil {
			return 0, err
		}
		k.Published = fromUnix(published)
		if dedup.Same(keys, k) {
			return original, nil
		}
	}
	return 0, rows.Err()
}

// reclassify re-evaluates every stored item in arrival order.
func reclassify(ctx context.Context, tx *sql.Tx) error {
	rules, err := loadRules(ctx, tx)
	if err != nil {
		return err
	}
	set, err := filter.Compile(rules)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE items SET status = 'pending', reason = '', dup_of = NULL`); err != nil {
		return err
	}
	type entry struct {
		item Item
		keys dedup.Keys
	}
	batch := func(after int64) (out []entry, err error) {
		rows, err := tx.QueryContext(ctx, `SELECT id, feed_id, url, title, author, content, categories, published, url_key, title_key, title_short
			FROM items WHERE id > ? ORDER BY id LIMIT 500`, after)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var e entry
			var categories string
			var published int64
			if err := rows.Scan(&e.item.ID, &e.item.FeedID, &e.item.URL, &e.item.Title, &e.item.Author, &e.item.Content,
				&categories, &published, &e.keys.URL, &e.keys.Title, &e.keys.TitleShort); err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(categories), &e.item.Categories); err != nil {
				return nil, err
			}
			e.keys.FeedID, e.keys.Published = e.item.FeedID, fromUnix(published)
			out = append(out, e)
		}
		return out, rows.Err()
	}
	var after int64
	for {
		entries, err := batch(after)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		for _, e := range entries {
			if err := classify(ctx, tx, set, e.item, e.keys); err != nil {
				return err
			}
			after = e.item.ID
		}
	}
}

// --- Rules ---

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadRules(ctx context.Context, q querier) ([]filter.Rule, error) {
	rows, err := q.QueryContext(ctx, `SELECT r.id, COALESCE(r.feed_id, 0), COALESCE(NULLIF(f.title, ''), f.url, ''), r.action, r.field, r.kind, r.pattern
		FROM rules r LEFT JOIN feeds f ON f.id = r.feed_id ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []filter.Rule
	for rows.Next() {
		var r filter.Rule
		if err := rows.Scan(&r.ID, &r.FeedID, &r.FeedTitle, &r.Action, &r.Field, &r.Kind, &r.Pattern); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Rules(ctx context.Context) ([]filter.Rule, error) { return loadRules(ctx, s.db) }

// AddRule validates and saves a rule, then applies it to stored items.
func (s *Store) AddRule(ctx context.Context, r filter.Rule) error {
	if _, err := filter.Compile([]filter.Rule{r}); err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rules (feed_id, action, field, kind, pattern) VALUES (NULLIF(?, 0), ?, ?, ?, ?)`,
			r.FeedID, r.Action, r.Field, r.Kind, r.Pattern); err != nil {
			return err
		}
		return reclassify(ctx, tx)
	})
}

func (s *Store) DeleteRule(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rules WHERE id = ?`, id); err != nil {
			return err
		}
		return reclassify(ctx, tx)
	})
}

// Prune deletes unstarred items last seen before cutoff. Items in a feed's latest
// snapshot stay whatever their age, or they would come back as new.
func (s *Store) Prune(ctx context.Context, cutoff time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM items WHERE NOT starred AND last_seen < ? AND last_seen <
			(SELECT MAX(latest.last_seen) FROM items latest WHERE latest.feed_id = items.feed_id)`, cutoff.Unix())
		return err
	})
}
