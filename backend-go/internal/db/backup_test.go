package db

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// withProjects makes a database with one project per name.
func withProjects(t *testing.T, path string, names ...string) {
	t.Helper()
	conn := open(t, path)
	for _, name := range names {
		exec(t, conn, "INSERT INTO projects (name, set_num) VALUES (?, '1234-1')", name)
	}
	conn.Close()
}

func projects(t *testing.T, path string) string {
	t.Helper()
	conn := raw(t, path)
	defer conn.Close()
	if got := value(t, conn, "PRAGMA quick_check"); got != "ok" {
		t.Errorf("quick_check: %s", got)
	}
	return value(t, conn, "SELECT coalesce(group_concat(name), '') FROM projects")
}

func backupOf(t *testing.T, path string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := Backup(context.Background(), path, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func write(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.sqlite3")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBackupOfADatabaseInUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brick_tidy.sqlite3")
	withProjects(t, path, "House")
	server := open(t, path)
	tx, err := server.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO projects (name, set_num) VALUES ('Car', '5678-1')"); err != nil {
		t.Fatal(err)
	}
	copied := backupOf(t, path)
	if !bytes.HasPrefix(copied, []byte("SQLite format 3\x00")) {
		t.Fatalf("not an SQLite file (%d bytes)", len(copied))
	}
	if got := projects(t, write(t, copied)); got != "House" {
		t.Errorf("the backup has %q: the open write belongs to no whole state", got)
	}
	if err := tx.Commit(); err != nil {
		t.Errorf("the backup broke the write: %v", err)
	}
}

func TestBackupWithoutADatabaseWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "none.sqlite3")
	if copied := backupOf(t, path); len(copied) != 0 {
		t.Errorf("%d bytes written", len(copied))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the database was created: %v", err)
	}
}

func TestBackupOfADamagedDatabaseFailsAndWritesNothing(t *testing.T) {
	path := write(t, []byte("this is not a database, but it is long enough to look like one to nobody at all"))
	var buf bytes.Buffer
	if err := Backup(context.Background(), path, &buf); err == nil {
		t.Error("no error")
	}
	if buf.Len() != 0 {
		t.Errorf("%d bytes written", buf.Len())
	}
}

func TestBackupAfterAKilledWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brick_tidy.sqlite3")
	killedWriter(t, path)
	if got := projects(t, write(t, backupOf(t, path))); got != "Old" {
		t.Errorf("projects %q", got)
	}
}
