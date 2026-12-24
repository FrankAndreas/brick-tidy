package catalog

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type table struct {
	name    string // of the CSV file and of the table
	columns []string
}

// tables are the CSV files that are imported, in this order. Other columns are ignored, so newer Rebrickable exports
// keep working.
var tables = []table{
	{"colors", []string{"id", "name", "rgb", "is_trans"}},
	{"parts", []string{"part_num", "name", "part_cat_id"}},
	{"sets", []string{"set_num", "name", "year", "theme_id", "num_parts", "img_url"}},
	{"inventories", []string{"id", "version", "set_num"}},
	{"inventory_parts", []string{"inventory_id", "part_num", "color_id", "quantity", "is_spare", "img_url"}},
	{"inventory_minifigs", []string{"inventory_id", "fig_num", "quantity"}},
	{"part_relationships", []string{"rel_type", "child_part_num", "parent_part_num"}},
}

var boolColumns = map[string]bool{"is_trans": true, "is_spare": true}

// Names are the catalog's CSV files, in the order they are imported.
func Names() []string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.name
	}
	return names
}

// ImportDirectory replaces each catalog table that has a CSV file (or .csv.gz) in dir, all in one transaction: a
// broken file leaves the whole database as it was. It returns the number of rows read per table.
//
// The files are read into temporary tables first, which locks nothing: the app works on with the old catalog. Only
// the copy at the end locks the database, for a few seconds.
func ImportDirectory(ctx context.Context, d *sql.DB, dir string) (map[string]int, error) {
	conn, err := d.Conn(ctx) // temporary tables belong to one connection
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	defer conn.Close()
	defer dropStaged(conn)
	counts := map[string]int{}
	for _, t := range tables {
		path := findCSV(dir, t.name)
		if path == "" {
			continue
		}
		n, err := stage(ctx, conn, t, path)
		if err != nil {
			return nil, fmt.Errorf("import: %s: %w", path, err)
		}
		counts[t.name] = n
	}
	if err := replaceTables(ctx, conn, counts); err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	return counts, nil
}

// stage reads the file into a temporary table like the catalog's, with the same indexes: SQLite then copies it as a
// whole, not row by row.
func stage(ctx context.Context, conn *sql.Conn, t table, path string) (count int, err error) {
	creates, err := createStaged(ctx, conn, t.name)
	if err != nil {
		return 0, err
	}
	// Not BeginTx, whose transactions lock the database from their beginning
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return 0, err
	}
	defer func() {
		end := "COMMIT"
		if err != nil {
			end = "ROLLBACK"
		}
		// Also once ctx has ended
		if _, endErr := conn.ExecContext(context.WithoutCancel(ctx), end); err == nil {
			err = endErr
		}
	}()
	for _, create := range creates {
		if _, err := conn.ExecContext(ctx, create); err != nil {
			return 0, err
		}
	}
	return readCSV(ctx, conn, t, path)
}

// createStaged are the statements that make the temporary table and its indexes, from the catalog's own.
func createStaged(ctx context.Context, conn *sql.Conn, name string) ([]string, error) {
	rows, err := conn.QueryContext(ctx,
		"SELECT type, sql FROM main.sqlite_master WHERE tbl_name = ? AND sql IS NOT NULL ORDER BY type = 'index'", name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var creates []string
	for rows.Next() {
		var kind, create string
		if err := rows.Scan(&kind, &create); err != nil {
			return nil, err
		}
		switch kind {
		case "table":
			create = strings.Replace(create, "CREATE TABLE ", "CREATE TEMP TABLE ", 1)
		case "index":
			create = strings.Replace(create, "CREATE INDEX ", "CREATE INDEX temp.", 1)
		default:
			continue
		}
		creates = append(creates, create)
	}
	return creates, rows.Err()
}

// replaceTables puts the staged tables in place of the catalog's.
func replaceTables(ctx context.Context, conn *sql.Conn, staged map[string]int) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range tables {
		if _, ok := staged[t.name]; !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM main."+t.name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO main."+t.name+" SELECT * FROM temp."+t.name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// dropStaged leaves the connection as it was: a temporary table hides the catalog's of the same name.
func dropStaged(conn *sql.Conn) {
	for _, t := range tables {
		if _, err := conn.ExecContext(context.Background(), "DROP TABLE IF EXISTS temp."+t.name); err != nil {
			// Not to be used again: the pool replaces a connection reported as bad
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return
		}
	}
}

func findCSV(dir, name string) string {
	for _, suffix := range []string{".csv", ".csv.gz"} {
		path := filepath.Join(dir, name+suffix)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// readCSV writes the file's rows to the temporary table, one by one. An empty value is NULL.
func readCSV(ctx context.Context, conn *sql.Conn, t table, path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var content io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		// Go's reader calls a file without a single byte "EOF", which here is an error like any other cut
		unpacked, err := gzip.NewReader(f)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		content = unpacked
	}
	reader := newCSVReader(bufio.NewReaderSize(content, 64<<10))

	header, err := readRow(reader)
	if err == io.EOF {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	at := map[string]int{} // of a name that comes twice, the last
	for i, name := range header {
		at[name] = i
	}
	insert, err := conn.PrepareContext(ctx, "INSERT OR REPLACE INTO temp."+t.name+" ("+strings.Join(t.columns, ", ")+
		") VALUES ("+strings.Repeat("?, ", len(t.columns)-1)+"?)")
	if err != nil {
		return 0, err
	}
	defer insert.Close()

	values := make([]any, len(t.columns))
	count := 0
	for {
		row, err := readRow(reader)
		if err == io.EOF {
			return count, nil
		} else if err != nil {
			return 0, err
		}
		if len(row) == 0 { // a blank line
			continue
		}
		for i, column := range t.columns {
			index, known := at[column]
			present := known && index < len(row)
			switch {
			case boolColumns[column]:
				if !present {
					return 0, fmt.Errorf("row %d has no %s", count+1, column)
				}
				values[i] = parseBool(row[index])
			case present && row[index] != "":
				values[i] = row[index]
			default:
				values[i] = nil
			}
		}
		// Without the context: with one, the driver starts a goroutine for every row
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if _, err := insert.Exec(values...); err != nil {
			return 0, fmt.Errorf("row %d: %w", count+1, err)
		}
		count++
	}
}

// readRow is the next record, which must be UTF-8; it is used up before the next is read.
func readRow(r *csvReader) ([]string, error) {
	row, err := r.read()
	if err != nil {
		return nil, err
	}
	for _, field := range row {
		if !utf8.ValidString(field) {
			return nil, errors.New("the file is not UTF-8")
		}
	}
	return row, nil
}

func parseBool(value string) int {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "t", "true", "1":
		return 1
	}
	return 0
}
