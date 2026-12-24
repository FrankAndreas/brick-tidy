package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// raw opens the file as another program would: none of Open's settings or schema.
func raw(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func open(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func exec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func value(t *testing.T, conn *sql.DB, query string) string {
	t.Helper()
	var found string
	if err := conn.QueryRow(query).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

// testdata/schema.sql is sqlite_master of a database the Python image made (init_db).
func TestSchemaIsPythons(t *testing.T) {
	conn := open(t, filepath.Join(t.TempDir(), "new", "folder", "brick_tidy.sqlite3"))
	rows, err := conn.Query("SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got strings.Builder
	for rows.Next() {
		var kind, name, table string
		var text sql.NullString
		if err := rows.Scan(&kind, &name, &table, &text); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&got, "-- %s %s %s\n", kind, name, table)
		if text.Valid {
			got.WriteString(text.String + ";\n")
		}
		got.WriteString("\n")
	}
	want, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("the schema differs from Python's:\n%s", got.String())
	}
}

func TestMigrationAddsColorColumnToExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite3")
	old := raw(t, path)
	exec(t, old, "CREATE TABLE detections (id INTEGER PRIMARY KEY, photo_id INTEGER)")
	old.Close()
	open(t, path).Close()
	conn := open(t, path) // idempotent
	rows, err := conn.Query("SELECT name FROM pragma_table_info('detections')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if !slices.Equal(columns, []string{"id", "photo_id", "color"}) {
		t.Errorf("columns %v", columns)
	}
}

// Python's sqlite3 leaves SQLite's defaults; the Go driver would lower "synchronous" on its own.
// Only the wait for another process is longer than Python's.
func TestOpenKeepsPythonsSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "with ? # and %41.sqlite3")
	conn := open(t, path)
	for pragma, want := range map[string]string{
		"foreign_keys": "1", "busy_timeout": "60000", "synchronous": "2", "journal_mode": "delete",
	} {
		if got := value(t, conn, "PRAGMA "+pragma); got != want {
			t.Errorf("%s is %s, want %s", pragma, got, want)
		}
	}
	if conn.Stats().MaxOpenConnections != 1 {
		t.Error("more than one connection")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the database is not under its own name: %v", err)
	}
	exec(t, conn, "PRAGMA journal_mode = wal")
	conn.Close()
	if got := value(t, open(t, path), "PRAGMA journal_mode"); got != "wal" {
		t.Errorf("journal mode changed to %s", got)
	}
}
