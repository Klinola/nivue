// Package state keeps the sync database that lives inside a library.
package state

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Klinola/nivue/internal/media"
)

const schema = `
CREATE TABLE IF NOT EXISTS assets (
	key      TEXT PRIMARY KEY,
	serial   TEXT NOT NULL,
	shutter  INTEGER NOT NULL,
	kind     TEXT NOT NULL,
	captured INTEGER NOT NULL,      -- unix nanoseconds, 0 if unknown
	size     INTEGER NOT NULL,
	sha256   TEXT NOT NULL,
	path     TEXT NOT NULL UNIQUE,  -- relative to the library, slash-separated
	added_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS seen (
	fingerprint TEXT PRIMARY KEY,
	key         TEXT NOT NULL,
	serial      TEXT NOT NULL,
	shutter     INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	captured    INTEGER NOT NULL,
	last_seen   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS copies (
	key       TEXT NOT NULL,   -- asset key
	target    TEXT NOT NULL,   -- backup root, as configured
	path      TEXT NOT NULL,   -- relative to the target
	sha256    TEXT NOT NULL,
	verified  INTEGER NOT NULL, -- unix nanoseconds of the last successful check
	PRIMARY KEY (key, target)
);
CREATE TABLE IF NOT EXISTS runs (
	id       INTEGER PRIMARY KEY,
	started  INTEGER NOT NULL,
	finished INTEGER,
	camera   TEXT NOT NULL,
	found    INTEGER NOT NULL DEFAULT 0,
	copied   INTEGER NOT NULL DEFAULT 0,
	failed   INTEGER NOT NULL DEFAULT 0,
	note     TEXT NOT NULL DEFAULT ''
);
`

// DB is the state database.
type DB struct{ db *sql.DB }

// Open opens or creates the database at path.
func Open(path string) (*DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: %s: %w", path, err)
	}
	return &DB{db}, nil
}

func (d *DB) Close() error { return d.db.Close() }

// Asset is a file in the library.
type Asset struct {
	Key     string
	ID      media.Identity
	Size    int64
	SHA256  string
	Path    string // relative to the library, slash-separated
	AddedAt time.Time
}

func unixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNano(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// PutAsset inserts or replaces the asset with the same key.
func (d *DB) PutAsset(a Asset) error {
	_, err := d.db.Exec(`INSERT INTO assets (key, serial, shutter, kind, captured, size, sha256, path, added_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET serial=excluded.serial, shutter=excluded.shutter, kind=excluded.kind,
			captured=excluded.captured, size=excluded.size, sha256=excluded.sha256, path=excluded.path`,
		a.Key, a.ID.Serial, a.ID.Shutter, string(a.ID.Kind), unixNano(a.ID.Captured), a.Size, a.SHA256, a.Path, unixNano(a.AddedAt))
	return err
}

// Assets returns every asset by key.
func (d *DB) Assets() (map[string]Asset, error) {
	rows, err := d.db.Query(`SELECT key, serial, shutter, kind, captured, size, sha256, path, added_at FROM assets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Asset{}
	for rows.Next() {
		var a Asset
		var kind string
		var captured, added int64
		if err := rows.Scan(&a.Key, &a.ID.Serial, &a.ID.Shutter, &kind, &captured, &a.Size, &a.SHA256, &a.Path, &added); err != nil {
			return nil, err
		}
		a.ID.Kind = media.Kind(kind)
		a.ID.Captured = fromNano(captured)
		a.AddedAt = fromNano(added)
		out[a.Key] = a
	}
	return out, rows.Err()
}

// Seen is a cached camera fingerprint → identity mapping.
type Seen struct {
	Fingerprint string
	Key         string
	ID          media.Identity
}

// LookupSeen returns the cached identity for a fingerprint.
func (d *DB) LookupSeen(fp string) (Seen, bool, error) {
	s := Seen{Fingerprint: fp}
	var kind string
	var captured int64
	err := d.db.QueryRow(`SELECT key, serial, shutter, kind, captured FROM seen WHERE fingerprint = ?`, fp).
		Scan(&s.Key, &s.ID.Serial, &s.ID.Shutter, &kind, &captured)
	if errors.Is(err, sql.ErrNoRows) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	s.ID.Kind = media.Kind(kind)
	s.ID.Captured = fromNano(captured)
	if _, err := d.db.Exec(`UPDATE seen SET last_seen = ? WHERE fingerprint = ?`, time.Now().UnixNano(), fp); err != nil {
		return s, true, err
	}
	return s, true, nil
}

// PutSeen caches the identity of a fingerprint.
func (d *DB) PutSeen(s Seen) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO seen (fingerprint, key, serial, shutter, kind, captured, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.Fingerprint, s.Key, s.ID.Serial, s.ID.Shutter, string(s.ID.Kind), unixNano(s.ID.Captured), time.Now().UnixNano())
	return err
}

// Run is one sync run.
type Run struct {
	ID       int64
	Started  time.Time
	Finished time.Time
	Camera   string
	Found    int
	Copied   int
	Failed   int
	Note     string
}

func (d *DB) StartRun(camera string) (int64, error) {
	r, err := d.db.Exec(`INSERT INTO runs (started, camera) VALUES (?, ?)`, time.Now().UnixNano(), camera)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (d *DB) FinishRun(r Run) error {
	_, err := d.db.Exec(`UPDATE runs SET finished = ?, found = ?, copied = ?, failed = ?, note = ? WHERE id = ?`,
		time.Now().UnixNano(), r.Found, r.Copied, r.Failed, r.Note, r.ID)
	return err
}

// LastRuns returns the most recent runs, newest first.
func (d *DB) LastRuns(n int) ([]Run, error) {
	rows, err := d.db.Query(`SELECT id, started, COALESCE(finished, 0), camera, found, copied, failed, note
		FROM runs ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		var s, f int64
		if err := rows.Scan(&r.ID, &s, &f, &r.Camera, &r.Found, &r.Copied, &r.Failed, &r.Note); err != nil {
			return nil, err
		}
		r.Started, r.Finished = fromNano(s), fromNano(f)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Copy records a verified copy of an asset in a backup location.
type Copy struct {
	Key      string
	Target   string
	Path     string
	SHA256   string
	Verified time.Time
}

// PutCopy records or refreshes a verified copy.
func (d *DB) PutCopy(c Copy) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO copies (key, target, path, sha256, verified) VALUES (?, ?, ?, ?, ?)`,
		c.Key, c.Target, c.Path, c.SHA256, unixNano(c.Verified))
	return err
}

// Copies returns the verified copies in one backup location, by asset key.
func (d *DB) Copies(target string) (map[string]Copy, error) {
	rows, err := d.db.Query(`SELECT key, path, sha256, verified FROM copies WHERE target = ?`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Copy{}
	for rows.Next() {
		c := Copy{Target: target}
		var v int64
		if err := rows.Scan(&c.Key, &c.Path, &c.SHA256, &v); err != nil {
			return nil, err
		}
		c.Verified = fromNano(v)
		out[c.Key] = c
	}
	return out, rows.Err()
}

// DropCopy forgets a copy that is no longer there.
func (d *DB) DropCopy(key, target string) error {
	_, err := d.db.Exec(`DELETE FROM copies WHERE key = ? AND target = ?`, key, target)
	return err
}
