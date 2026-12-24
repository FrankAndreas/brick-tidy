package catalog

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// While an import reads its files, which takes a minute on a NAS, the app keeps working with the old catalog.
func TestTheAppWorksDuringAnImport(t *testing.T) {
	d := catalogDB(t)
	var path string
	if err := d.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	app, err := sql.Open("sqlite3", "file:"+path+"?_busy_timeout=200&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	// The last file is a pipe: the import has read all others and waits for its rows
	dir := csvDir(t, map[string][]byte{"parts.csv": []byte("part_num,name,part_cat_id\n5,New,1\n")})
	pipe := filepath.Join(dir, "part_relationships.csv")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	imported := make(chan error, 1)
	go func() {
		_, err := ImportDirectory(ctx, d, dir)
		imported <- err
	}()
	opened := make(chan *os.File, 1)
	go func() {
		f, _ := os.OpenFile(pipe, os.O_WRONLY, 0) // returns once the import opens the file
		opened <- f
	}()
	var w *os.File
	select {
	case w = <-opened:
	case err := <-imported:
		t.Fatal("the import ended early: ", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the import never read the last file")
	}
	// More than the import's buffers hold, so its table is being filled
	fmt.Fprint(w, "rel_type,child_part_num,parent_part_num\n"+strings.Repeat("M,1,2\n", 40000))

	if _, err := app.Exec("INSERT INTO projects (name, set_num) VALUES ('House', '1234-1')"); err != nil {
		t.Error("writing during the import:", err)
	}
	var name string
	if err := app.QueryRow("SELECT name FROM parts WHERE part_num = '3001'").Scan(&name); err != nil {
		t.Error("the old catalog during the import:", err)
	}
	w.Close()
	if err := <-imported; err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow("SELECT name FROM parts WHERE part_num = '5'").Scan(&name); err != nil || name != "New" {
		t.Error("the new catalog:", name, err)
	}
	if err := app.QueryRow("SELECT name FROM projects").Scan(&name); err != nil {
		t.Error("the project made during the import:", err)
	}
}
