package catalog

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const downloadURL = "https://cdn.rebrickable.com/media/downloads/%s.csv.gz"

// downloadIdle is how long the server may be silent, as httpx's timeout of 120 s counts: a large file on a slow line
// takes as long as it takes.
var downloadIdle = 120 * time.Second

// Download writes the latest CSV files of Rebrickable to dir, following redirects. As in Python, a download that
// breaks off leaves a damaged file under its name; the import refuses it.
func Download(ctx context.Context, client *http.Client, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	for _, name := range Names() {
		url := fmt.Sprintf(downloadURL, name)
		fmt.Println("Downloading " + url)
		if err := downloadFile(ctx, client, url, filepath.Join(dir, name+".csv.gz")); err != nil {
			return fmt.Errorf("download %s: %w", url, err)
		}
	}
	return nil
}

func downloadFile(ctx context.Context, client *http.Client, url, target string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	silence := time.AfterFunc(downloadIdle, cancel)
	defer silence.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	f, err := os.Create(target)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, readerFunc(func(p []byte) (int, error) {
		silence.Reset(downloadIdle)
		return resp.Body.Read(p)
	}))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
