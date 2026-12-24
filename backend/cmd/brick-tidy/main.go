// Command brick-tidy is the whole backend:
//
//	brick-tidy serve                                  the app, on port 8080 (the default command)
//	brick-tidy healthcheck                            exit 0 if the running app answers
//	brick-tidy import-catalog [--download] [--dir D]  the Rebrickable CSVs into the database
//	brick-tidy backup <path|->                        a consistent copy of the database, also while the app runs
//	brick-tidy restore <path|->                       a backup back into the database; stop the app first
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/frankandreas/brick-tidy/backend/internal/ai"
	"github.com/frankandreas/brick-tidy/backend/internal/api"
	"github.com/frankandreas/brick-tidy/backend/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend/internal/config"
	"github.com/frankandreas/brick-tidy/backend/internal/db"
	"github.com/frankandreas/brick-tidy/backend/internal/recognize"
)

const port = "8080"

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run runs one command. stdout carries only what the command is asked for: a backup goes there.
func run(args []string, getenv func(string) string, stdin io.Reader, stdout io.Writer) error {
	command := "serve"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "serve", "healthcheck":
		if len(args) != 0 {
			return fmt.Errorf("usage: brick-tidy %s", command)
		}
	case "backup", "restore":
		if len(args) != 1 {
			return fmt.Errorf("usage: brick-tidy %s <path|->", command)
		}
	case "import-catalog":
	default:
		return fmt.Errorf("unknown command %q (serve, healthcheck, import-catalog, backup, restore)", command)
	}
	if command == "healthcheck" {
		return healthcheck()
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal stops the command in good order, a second one kills it
	context.AfterFunc(ctx, stop)
	switch command {
	case "serve":
		return serve(ctx, cfg)
	case "import-catalog":
		return importCatalog(ctx, cfg, args, stdout)
	case "backup":
		return backup(ctx, cfg, args[0], stdout)
	default:
		return restore(ctx, cfg, args[0], stdin)
	}
}

func serve(ctx context.Context, cfg config.Config) error {
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer d.Close()
	for _, dir := range []string{cfg.PhotosDir(), cfg.CropsDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	server, err := newServer(cfg, d, slog.Default())
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return err
	}
	server.RemoveCutOffUploads() // the port is ours, so no upload is running
	slog.Info("Brick Tidy listening", "port", port, "data", cfg.DataDir)
	return serveUntil(ctx, listener, server.Handler())
}

// newServer chooses the services; the AI's is logged.
func newServer(cfg config.Config, d *sql.DB, log *slog.Logger) (*api.Server, error) {
	client, err := ai.New(cfg, log)
	if err != nil {
		return nil, err
	}
	sets := &recognize.SetIdentifier{Brickognize: recognize.NewBrickognizeSets(cfg.BrickognizeSetsURL),
		Threshold: cfg.ConfidenceThreshold}
	server := &api.Server{Config: cfg, DB: d, Recognizer: recognize.NewBrickognize(cfg.BrickognizeURL), Sets: sets}
	if client != nil {
		sets.AI = &recognize.AISets{AI: client}
		server.Fallback = &recognize.AIParts{AI: client}
	}
	if cfg.RebrickableAPIKey != "" {
		server.Rebrickable = recognize.NewRebrickable(cfg.RebrickableAPIKey)
	}
	return server, nil
}

// serveUntil answers the listener's requests until ctx ends. Then it takes no more and waits for those running, as
// uvicorn does; Docker kills the app if that takes longer than its patience.
func serveUntil(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		return server.Shutdown(context.Background())
	}
}

// healthcheck asks the running app for its status, which needs the database.
func healthcheck() error {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://localhost:" + port + "/api/status")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/api/status answered %s", resp.Status)
	}
	return nil
}

// importCatalog imports the Rebrickable CSVs, which it downloads first if asked to.
func importCatalog(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("import-catalog", flag.ContinueOnError)
	download := flags.Bool("download", false, "download the latest CSVs first")
	dir := flags.String("dir", cfg.RebrickableDir(), "CSV directory")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("usage: brick-tidy import-catalog [--download] [--dir D]")
	}
	csvDir := filepath.Clean(*dir)
	if *download {
		if err := catalog.Download(ctx, &http.Client{}, csvDir); err != nil {
			return err
		}
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer d.Close()
	counts, err := catalog.ImportDirectory(ctx, d, csvDir)
	if err != nil {
		return err
	}
	if len(counts) == 0 {
		return fmt.Errorf("No Rebrickable CSVs found in %s. Use --download.", csvDir)
	}
	for _, name := range catalog.Names() {
		if count, ok := counts[name]; ok {
			fmt.Fprintf(stdout, "%-20s %9d rows\n", name, count)
		}
	}
	return nil
}

// backup writes the database to dest, or to stdout for "-". A file is written beside dest first, so dest is the whole
// backup or left as it was; without a database there is none.
func backup(ctx context.Context, cfg config.Config, dest string, stdout io.Writer) error {
	if dest == "-" {
		return db.Backup(ctx, cfg.DBPath(), stdout)
	}
	f, err := os.CreateTemp(filepath.Dir(dest), ".brick-tidy-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already after the rename
	err = db.Backup(ctx, cfg.DBPath(), f)
	info, statErr := f.Stat()
	if err = errors.Join(err, statErr, f.Sync(), f.Close()); err != nil || info.Size() == 0 {
		return err
	}
	return os.Rename(f.Name(), dest)
}

func restore(ctx context.Context, cfg config.Config, source string, stdin io.Reader) error {
	if source != "-" {
		f, err := os.Open(source)
		if err != nil {
			return err
		}
		defer f.Close()
		stdin = f
	}
	return db.Restore(ctx, cfg.DBPath(), stdin)
}
