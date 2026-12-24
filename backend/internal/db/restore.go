package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/mattn/go-sqlite3"
)

// tables are those of the first release: every Brick Tidy database has them. Open adds what came later.
var tables = []string{"colors", "parts", "sets", "inventories", "inventory_parts", "inventory_minifigs",
	"part_relationships", "projects", "photos", "detections", "project_parts"}

// companions are the files SQLite keeps beside a database.
var companions = []string{"-journal", "-wal", "-shm"}

// Restore replaces the database at path by the backup r holds. The backup is written beside it and checked as a whole
// first; only then does it take the database's name, keeping its permissions and owner. A file that is no whole Brick
// Tidy database is refused and nothing changes. The server must be stopped: it would go on writing to the old file. Only
// one that is writing at this moment is noticed, and refused.
func Restore(ctx context.Context, path string, r io.Reader) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("restore: %w", err)
		}
	}()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// What a restore that was killed left behind is as large as the database
	if left, err := filepath.Glob(filepath.Join(dir, ".brick-tidy-restore-*")); err == nil {
		for _, name := range left {
			os.Remove(name)
		}
	}
	f, err := os.CreateTemp(dir, ".brick-tidy-restore-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		os.Remove(tmp) // gone already after the rename
		for _, suffix := range companions {
			os.Remove(tmp + suffix)
		}
	}()
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Sync(), f.Close(), ctx.Err()); err != nil {
		return err
	}
	if err := check(ctx, tmp); err != nil {
		return fmt.Errorf("the backup can't be used: %w", err)
	}
	if err := takeOver(tmp, path); err != nil {
		return err
	}
	// A write that was cut off left a journal; SQLite finishes with it before the database goes
	if err := settle(ctx, path); err != nil {
		return err
	}
	// What is still there belongs to the old content: SQLite would apply it to the new one
	for _, suffix := range companions {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// check tells whether the file is a whole Brick Tidy database. Another app's must be refused: it would replace the
// projects.
func check(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	magic := []byte("SQLite format 3\x00")
	head := make([]byte, len(magic))
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, magic) {
		return errors.New("not an SQLite database")
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	conn, err := sql.Open("sqlite3", dsn(path, "mode=ro"))
	if err != nil {
		return err
	}
	defer conn.Close()
	var pages, pageSize int64
	if err := errors.Join(conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages),
		conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize)); err != nil {
		return err
	}
	if info.Size() < pages*pageSize {
		return errors.New("the database is cut off")
	}
	if err := quickCheck(ctx, conn); err != nil {
		return fmt.Errorf("damaged: %w", err)
	}
	for _, table := range tables {
		var found int
		err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?",
			table).Scan(&found)
		if err != nil {
			return err
		}
		if found == 0 {
			return fmt.Errorf("not a Brick Tidy database (no table %s)", table)
		}
	}
	return nil
}

// takeOver gives the file tmp the permissions and, where this process may, the owner of the database at path; without
// one the owner of its folder, who is the app's user.
func takeOver(tmp, path string) error {
	mode := os.FileMode(0o644)
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if info, err = os.Stat(filepath.Dir(path)); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		mode = info.Mode().Perm()
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(tmp, int(owner.Uid), int(owner.Gid)) // only root may give a file away
	}
	return os.Chmod(tmp, mode)
}

// settle opens the database at path for writing once, so that SQLite rolls back what a killed process left half
// written and merges a log. A database too damaged for that is replaced anyway; one that is being written to is an error.
func settle(ctx context.Context, path string) error {
	conn, err := sql.Open("sqlite3", dsn(path, "mode=rw&_busy_timeout=5000&_txlock=exclusive"))
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	var refused sqlite3.Error
	if errors.As(err, &refused) && (refused.Code == sqlite3.ErrBusy || refused.Code == sqlite3.ErrLocked) {
		return errors.New("the database is in use: stop the app first")
	}
	if err == nil {
		_ = tx.Rollback()
	}
	return ctx.Err()
}

// syncDir makes the rename last through a power failure.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
