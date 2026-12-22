package catalog

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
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
func ImportDirectory(ctx context.Context, d *sql.DB, dir string) (map[string]int, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	defer tx.Rollback()
	counts := map[string]int{}
	for _, t := range tables {
		path := findCSV(dir, t.name)
		if path == "" {
			continue
		}
		n, err := importCSV(ctx, tx, t, path)
		if err != nil {
			return nil, fmt.Errorf("import: %s: %w", path, err)
		}
		counts[t.name] = n
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	return counts, nil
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

// importCSV replaces the table's rows by the file's, which is read row by row. An empty value is NULL.
func importCSV(ctx context.Context, tx *sql.Tx, t table, path string) (int, error) {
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

	if _, err := tx.ExecContext(ctx, "DELETE FROM "+t.name); err != nil {
		return 0, err
	}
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
	insert, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO "+t.name+" ("+strings.Join(t.columns, ", ")+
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
		// Without the context: with one, the driver starts a goroutine for every row. A context that ends rolls
		// the transaction back, and the next row fails
		if _, err := insert.Exec(values...); err != nil {
			if ctx.Err() != nil { // the driver would say that the transaction is over
				return 0, ctx.Err()
			}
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
