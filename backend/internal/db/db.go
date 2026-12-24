// Package db is the database: one SQLite file, with its schema and migration, backup and restore. The
// app's former Python version (the way back in docs/deploy-nas.md) reads and writes the same file.
package db

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

// schema is the same text as in the Python version: SQLite keeps it in sqlite_master.
const schema = `
-- Rebrickable catalog (imported from CSV downloads)
CREATE TABLE IF NOT EXISTS colors (
    id        INTEGER PRIMARY KEY,
    name      TEXT NOT NULL,
    rgb       TEXT,
    is_trans  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS parts (
    part_num    TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    part_cat_id INTEGER
);
CREATE TABLE IF NOT EXISTS sets (
    set_num   TEXT PRIMARY KEY,
    name      TEXT NOT NULL,
    year      INTEGER,
    theme_id  INTEGER,
    num_parts INTEGER,
    img_url   TEXT
);
CREATE TABLE IF NOT EXISTS inventories (
    id      INTEGER PRIMARY KEY,
    version INTEGER NOT NULL,
    set_num TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS ix_inventories_set ON inventories(set_num);
CREATE TABLE IF NOT EXISTS inventory_parts (
    inventory_id INTEGER NOT NULL,
    part_num     TEXT NOT NULL,
    color_id     INTEGER NOT NULL,
    quantity     INTEGER NOT NULL,
    is_spare     INTEGER NOT NULL DEFAULT 0,
    img_url      TEXT
);
CREATE INDEX IF NOT EXISTS ix_inventory_parts_inv ON inventory_parts(inventory_id);
CREATE TABLE IF NOT EXISTS inventory_minifigs (
    inventory_id INTEGER NOT NULL,
    fig_num      TEXT NOT NULL,
    quantity     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS ix_inventory_minifigs_inv ON inventory_minifigs(inventory_id);
-- M = mold variant, A = alternate, P = print (child is a printed version of parent), ...
CREATE TABLE IF NOT EXISTS part_relationships (
    rel_type        TEXT NOT NULL,
    child_part_num  TEXT NOT NULL,
    parent_part_num TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS ix_part_rel_child ON part_relationships(child_part_num);
CREATE INDEX IF NOT EXISTS ix_part_rel_parent ON part_relationships(parent_part_num);

-- Rebrickable API answers: BrickLink part ID -> Rebrickable part numbers (JSON list).
CREATE TABLE IF NOT EXISTS bricklink_parts (
    bricklink_id TEXT PRIMARY KEY,
    part_nums    TEXT NOT NULL
);

-- App state
CREATE TABLE IF NOT EXISTS projects (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL,
    set_num    TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS photos (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('build', 'pile')),
    path       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
-- One row per brick crop; candidates is the recognizer output as JSON.
CREATE TABLE IF NOT EXISTS detections (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    photo_id   INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
    crop_path  TEXT NOT NULL,
    bbox       TEXT,
    candidates TEXT NOT NULL DEFAULT '[]',
    error      TEXT,
    color      TEXT,  -- measured brick color, "RRGGBB"
    status     TEXT NOT NULL DEFAULT 'pending'
               CHECK (status IN ('pending', 'confirmed', 'rejected')),
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
-- Parts known to be present: in the partial build, or found later in a pile.
CREATE TABLE IF NOT EXISTS project_parts (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    part_num     TEXT NOT NULL,
    color_id     INTEGER NOT NULL,
    quantity     INTEGER NOT NULL CHECK (quantity > 0),
    source       TEXT NOT NULL CHECK (source IN ('build', 'found')),
    detection_id INTEGER REFERENCES detections(id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS ix_project_parts_project ON project_parts(project_id);
`

// migrations are the columns added after the first release.
var migrations = []struct{ table, column, definition string }{
	{"detections", "color", "TEXT"},
}

// dsn names the file at path for SQLite, with options; "?", "#" and "%" are part of the name, not of the options.
func dsn(path, options string) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + options
}

// Open opens the database at path, makes its folder and brings it up to date. There is one connection, which takes
// the requests in turn: inside a transaction use only the transaction. Foreign keys are on. It waits up to a minute
// for another process: the end of a catalog import can lock the database for more than Python's 5 s on a NAS. The
// journal mode stays as it is, and "synchronous" stays FULL, SQLite's default, which the Go driver would otherwise
// lower.
func Open(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	// _txlock: a transaction takes the write lock when it begins, so it waits for another process (an import) then
	// instead of failing at its first write
	conn, err := sql.Open("sqlite3", dsn(path, "_foreign_keys=on&_busy_timeout=60000&_synchronous=FULL&_txlock=immediate"))
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	conn.SetMaxOpenConns(1)
	if err := setUp(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	return conn, nil
}

func setUp(conn *sql.DB) error {
	if _, err := conn.Exec(schema); err != nil {
		return err
	}
	for _, m := range migrations {
		var found int
		err := conn.QueryRow("SELECT count(*) FROM pragma_table_info(?) WHERE name = ?", m.table, m.column).Scan(&found)
		if err != nil {
			return err
		}
		if found == 0 {
			if _, err := conn.Exec("ALTER TABLE " + m.table + " ADD COLUMN " + m.column + " " + m.definition); err != nil {
				return err
			}
		}
	}
	return nil
}
