package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtures = "../../internal/catalog/testdata/fixtures"

func call(t *testing.T, data string, stdin io.Reader, args ...string) (string, error) {
	t.Helper()
	getenv := func(name string) string {
		if name == "DATA_DIR" {
			return data
		}
		return ""
	}
	var out bytes.Buffer
	err := run(args, getenv, stdin, &out)
	return out.String(), err
}

func TestImportCatalogPrintsPythonsTable(t *testing.T) {
	out, err := call(t, t.TempDir(), nil, "import-catalog", "--dir", fixtures)
	if err != nil {
		t.Fatal(err)
	}
	want := "colors                       3 rows\n" +
		"parts                        6 rows\n" +
		"sets                         2 rows\n" +
		"inventories                  3 rows\n" +
		"inventory_parts              6 rows\n" +
		"inventory_minifigs           1 rows\n" +
		"part_relationships           3 rows\n"
	if out != want {
		t.Errorf("%q", out)
	}
}

func TestImportCatalogWithoutCSVsFailsAsPython(t *testing.T) {
	data := t.TempDir()
	_, err := call(t, data, nil, "import-catalog")
	want := "No Rebrickable CSVs found in " + filepath.Join(data, "rebrickable") + ". Use --download."
	if err == nil || err.Error() != want {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(data, "brick_tidy.sqlite3")); err != nil {
		t.Error("Python creates the database first:", err)
	}
}

func TestBackupAndRestoreCommands(t *testing.T) {
	data := t.TempDir()
	out := filepath.Join(t.TempDir(), "backup.sqlite3")
	// No database: nothing on stdout, no file
	for _, dest := range []string{"-", out} {
		if got, err := call(t, data, nil, "backup", dest); err != nil || got != "" {
			t.Error(got, err)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("a file was written", err)
	}
	if _, err := call(t, data, nil, "import-catalog", "--dir", fixtures); err != nil {
		t.Fatal(err)
	}
	if got, err := call(t, data, nil, "backup", out); err != nil || got != "" {
		t.Fatal(got, err)
	}
	stream, err := call(t, data, nil, "backup", "-")
	if err != nil || !strings.HasPrefix(stream, "SQLite format 3\x00") {
		t.Fatal(len(stream), err)
	}
	for source, stdin := range map[string]io.Reader{"-": strings.NewReader(stream), out: nil} {
		other := filepath.Join(t.TempDir(), "data") // not there yet
		if got, err := call(t, other, stdin, "restore", source); err != nil || got != "" {
			t.Fatal(got, err)
		}
		if _, err := os.Stat(filepath.Join(other, "brick_tidy.sqlite3")); err != nil {
			t.Error(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil || len(entries) != 1 {
		t.Error("left beside the backup:", entries, err)
	}
}

func TestUnknownCommandsAndArguments(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {"backup"}, {"restore"}, {"backup", "a", "b"}, {"serve", "x"},
		{"healthcheck", "x"}, {"import-catalog", "x"}, {"import-catalog", "--nope"}} {
		if _, err := call(t, t.TempDir(), nil, args...); err == nil {
			t.Error(args, "no error")
		}
	}
}

func TestServeWaitsForRunningRequests(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- serveUntil(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(started)
			<-finish
			w.Write([]byte("done"))
		}))
	}()
	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + listener.Addr().String())
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- string(body)
	}()
	<-started
	stop()
	select {
	case err := <-served:
		t.Fatal("stopped with a request running:", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(finish)
	if got := <-answer; got != "done" {
		t.Error(got)
	}
	if err := <-served; err != nil {
		t.Error(err)
	}
}
