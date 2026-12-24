package db

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// names are the files in the folder.
func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		found = append(found, e.Name())
	}
	return strings.Join(found, " ")
}

func restore(path string, content []byte) error {
	return Restore(context.Background(), path, bytes.NewReader(content))
}

func TestRestoreRefusesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "brick_tidy.sqlite3")
	withProjects(t, target, "House")
	before, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(t.TempDir(), "source.sqlite3")
	big := open(t, source)
	for range 200 {
		exec(t, big, "INSERT INTO projects (name, set_num) VALUES (hex(randomblob(200)), '1234-1')")
	}
	big.Close()
	whole := backupOf(t, source)

	other := filepath.Join(t.TempDir(), "other.db")
	foreign := raw(t, other)
	exec(t, foreign, "CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT, set_num TEXT)")
	exec(t, foreign, "CREATE TABLE users (id INTEGER PRIMARY KEY)")
	foreign.Close()
	otherApp, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string][]byte{
		"nothing":                       nil,
		"text":                          []byte("id,name\n1,House\n"),
		"the header alone":              whole[:100],
		"a cut-off database":            whole[:len(whole)/2],
		"a database missing a page":     whole[:len(whole)-4096],
		"another app's database":        otherApp,
		"a database with a broken page": append(append([]byte{}, whole[:4096]...), make([]byte, len(whole)-4096)...),
	} {
		if err := restore(target, content); err == nil {
			t.Errorf("%s was restored", name)
		}
		after, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("%s: the database changed", name)
		}
		if got := names(t, dir); got != "brick_tidy.sqlite3" {
			t.Errorf("%s: the folder holds %q", name, got)
		}
	}

	fresh := t.TempDir()
	if err := restore(filepath.Join(fresh, "brick_tidy.sqlite3"), []byte("text")); err == nil {
		t.Error("text was restored")
	}
	if got := names(t, fresh); got != "" {
		t.Errorf("an empty folder now holds %q", got)
	}
}

// killedWriter leaves a database with the project "Old" and the journal of a write that didn't finish, as a killed
// process does: SQLite would apply it to whatever has the database's name.
func killedWriter(t *testing.T, target string) {
	t.Helper()
	withProjects(t, target, "Old")
	conn := open(t, target)
	exec(t, conn, "PRAGMA cache_size = 1")
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 200 {
		if _, err := tx.Exec("INSERT INTO projects (name, set_num) VALUES (hex(randomblob(200)), 'x')"); err != nil {
			t.Fatal(err)
		}
	}
	saved := map[string][]byte{}
	for _, suffix := range []string{"", "-journal"} {
		content, err := os.ReadFile(target + suffix)
		if err != nil {
			t.Fatal(err)
		}
		saved[suffix] = content
	}
	tx.Rollback()
	conn.Close()
	for suffix, content := range saved {
		if err := os.WriteFile(target+suffix, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoreReplacesAndRemovesJournals(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.sqlite3")
	withProjects(t, source, "Backup")
	whole := backupOf(t, source)

	for name, prepare := range map[string]func(t *testing.T, target string){
		"no database yet": func(*testing.T, string) {},
		"an older one":    func(t *testing.T, target string) { withProjects(t, target, "Old") },
		"a damaged one with a journal and a log": func(t *testing.T, target string) {
			for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
				if err := os.WriteFile(target+suffix, []byte(strings.Repeat("junk", 600)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
		"one whose writer was killed": killedWriter,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "brick_tidy.sqlite3")
			prepare(t, target)
			if err := restore(target, whole); err != nil {
				t.Fatal(err)
			}
			if got := names(t, dir); got != "brick_tidy.sqlite3" {
				t.Errorf("the folder holds %q", got)
			}
			if got := projects(t, target); got != "Backup" {
				t.Errorf("projects %q", got)
			}
		})
	}
}

// A backup of the first release has no bricklink_parts table and no detections.color; Open adds both.
func TestRestoreTakesAnOlderVersionsDatabase(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.sqlite3")
	withProjects(t, source, "First")
	old := raw(t, source)
	exec(t, old, "DROP TABLE bricklink_parts")
	exec(t, old, "ALTER TABLE detections DROP COLUMN color")
	old.Close()
	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "brick_tidy.sqlite3")
	if err := restore(target, content); err != nil {
		t.Fatal(err)
	}
	open(t, target).Close()
	if got := projects(t, target); got != "First" {
		t.Errorf("projects %q", got)
	}
}

func TestRestoreRefusesADatabaseBeingWritten(t *testing.T) {
	t.Parallel() // it waits 5 s
	source := filepath.Join(t.TempDir(), "source.sqlite3")
	withProjects(t, source, "Backup")
	target := filepath.Join(t.TempDir(), "brick_tidy.sqlite3")
	withProjects(t, target, "Old")
	tx, err := open(t, target).Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := restore(target, backupOf(t, source)); err == nil || !strings.Contains(err.Error(), "stop the app first") {
		t.Errorf("error %v", err)
	}
	tx.Rollback()
	if got := projects(t, target); got != "Old" {
		t.Errorf("projects %q", got)
	}
}

func TestRestoreRemovesWhatAKilledOneLeft(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.sqlite3")
	withProjects(t, source, "Backup")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".brick-tidy-restore-123"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restore(filepath.Join(dir, "brick_tidy.sqlite3"), backupOf(t, source)); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dir); got != "brick_tidy.sqlite3" {
		t.Errorf("the folder holds %q", got)
	}
}
