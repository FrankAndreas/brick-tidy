package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Backup writes a consistent copy of the database at path to w, also while the server writes: SQLite's VACUUM INTO,
// which reads one snapshot, into a temporary file, which is checked and only then copied out. It writes nothing if
// there is no database (the update script's sign for "nothing to back up").
func Backup(ctx context.Context, path string, w io.Writer) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	tmp, err := os.MkdirTemp("", ".brick-tidy-backup-")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer os.RemoveAll(tmp)
	copyPath := filepath.Join(tmp, "brick_tidy.sqlite3")
	if err := vacuumInto(ctx, path, copyPath); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err := checkCopy(ctx, copyPath); err != nil {
		return fmt.Errorf("backup: the copy is damaged: %w", err)
	}
	f, err := os.Open(copyPath)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

func vacuumInto(ctx context.Context, path, dest string) error {
	// Read-only. An import holds the database for longer than a request would wait
	conn, err := sql.Open("sqlite3", dsn(path, "mode=ro&_busy_timeout=60000"))
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.ExecContext(ctx, "VACUUM INTO ?", dest)
	return err
}

func checkCopy(ctx context.Context, path string) error {
	conn, err := sql.Open("sqlite3", dsn(path, "mode=ro"))
	if err != nil {
		return err
	}
	defer conn.Close()
	return quickCheck(ctx, conn)
}

// quickCheck runs PRAGMA quick_check, so a damaged database never becomes a backup or replaces one.
func quickCheck(ctx context.Context, conn *sql.DB) error {
	var found string
	if err := conn.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&found); err != nil {
		return err
	}
	if found != "ok" {
		return errors.New(found)
	}
	return nil
}
