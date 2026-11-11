// Package store persists the outbound span spool and the exported-span ledger in SQLite.
package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Item is a queued span payload.
type Item struct {
	SpanID  string
	Payload []byte
}

// Stats reports spool and ledger sizes.
type Stats struct{ Queued, Exported int }

// Store is a SQLite-backed spool and exported ledger.
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS spool(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  span_id TEXT UNIQUE NOT NULL,
  payload BLOB NOT NULL,
  enqueued_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS exported(
  span_id TEXT PRIMARY KEY,
  exported_at INTEGER NOT NULL);`

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Enqueue adds items not already exported or spooled and returns how many were added.
func (s *Store) Enqueue(items []Item) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	added := 0
	for _, it := range items {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM exported WHERE span_id=?`, it.SpanID).Scan(&one)
		if err == nil {
			continue
		}
		if err != sql.ErrNoRows {
			return 0, err
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO spool(span_id,payload,enqueued_at) VALUES(?,?,?)`, it.SpanID, it.Payload, now)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		added += int(n)
	}
	return added, tx.Commit()
}

// Next returns up to n oldest items without removing them.
func (s *Store) Next(n int) ([]Item, error) {
	rows, err := s.db.Query(`SELECT span_id,payload FROM spool ORDER BY seq LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.SpanID, &it.Payload); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Ack removes spans from the spool and records them as exported, atomically.
func (s *Store) Ack(spanIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	for _, id := range spanIDs {
		if _, err := tx.Exec(`DELETE FROM spool WHERE span_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO exported(span_id,exported_at) VALUES(?,?)`, id, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Drop removes spans from the spool without recording them as exported.
func (s *Store) Drop(spanIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range spanIDs {
		if _, err := tx.Exec(`DELETE FROM spool WHERE span_id=?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Forget removes spans from the exported ledger so they can be enqueued again.
func (s *Store) Forget(spanIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range spanIDs {
		if _, err := tx.Exec(`DELETE FROM exported WHERE span_id=?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Trim drops the oldest spooled items beyond max and returns how many were dropped.
func (s *Store) Trim(max int) (int, error) {
	if max < 0 {
		return 0, fmt.Errorf("store: negative max %d", max)
	}
	res, err := s.db.Exec(`DELETE FROM spool WHERE seq NOT IN (SELECT seq FROM spool ORDER BY seq DESC LIMIT ?)`, max)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Stats returns current counts.
func (s *Store) Stats() (Stats, error) {
	var st Stats
	err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM spool),(SELECT COUNT(*) FROM exported)`).Scan(&st.Queued, &st.Exported)
	return st, err
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }
