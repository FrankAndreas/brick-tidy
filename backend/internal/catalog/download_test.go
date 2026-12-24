package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type toServer struct{ server *url.URL }

// RoundTrip sends what would go to Rebrickable to the local server.
func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "cdn.rebrickable.com" {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = t.server.Scheme, t.server.Host
	}
	return http.DefaultTransport.RoundTrip(r)
}

func fake(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: toServer{u}}
}

func TestDownloadFollowsRedirectsAndWritesEveryFile(t *testing.T) {
	client := fake(t, func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/media/downloads/")
		if name != r.URL.Path {
			http.Redirect(w, r, "/moved/"+name, http.StatusFound)
			return
		}
		w.Write([]byte("content of " + r.URL.Path))
	})
	dir := filepath.Join(t.TempDir(), "rebrickable")
	if err := Download(context.Background(), client, dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 7 {
		t.Fatal(entries, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "inventory_parts.csv.gz"))
	if err != nil || string(got) != "content of /moved/inventory_parts.csv.gz" {
		t.Error(string(got), err)
	}
}

func TestDownloadStopsAtARefusalWithoutAFile(t *testing.T) {
	client := fake(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	dir := t.TempDir()
	err := Download(context.Background(), client, dir)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Error(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Error("written:", entries)
	}
}

func TestDownloadGivesUpOnASilentServer(t *testing.T) {
	old := downloadIdle
	downloadIdle = 100 * 1e6 // 100 ms
	defer func() { downloadIdle = old }()
	release := make(chan struct{})
	client := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("start"))
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	if err := Download(context.Background(), client, t.TempDir()); err == nil {
		t.Error("no error")
	}
}

// Whatever goes wrong, the files of the last download stay as they were, all of them: the old and the new ones
// don't mix, and nothing else is left.
func TestDownloadThatBreaksOffChangesNothing(t *testing.T) {
	client := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sets.csv.gz") { // the third file
			w.Header().Set("Content-Length", "1000")
		}
		w.Write([]byte("new"))
	})
	dir := t.TempDir()
	for _, name := range Names() {
		if err := os.WriteFile(filepath.Join(dir, name+".csv.gz"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Download(context.Background(), client, dir); err == nil {
		t.Error("no error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(Names()) {
		t.Error(entries)
	}
	for _, name := range Names() {
		if got, err := os.ReadFile(filepath.Join(dir, name+".csv.gz")); err != nil || string(got) != "old" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// A download that was killed leaves its folder; the next one removes it.
func TestDownloadRemovesWhatAKilledOneLeft(t *testing.T) {
	client := fake(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("new")) })
	dir := t.TempDir()
	left := filepath.Join(dir, ".download", "colors.csv.gz")
	if err := os.MkdirAll(filepath.Dir(left), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(left, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Download(context.Background(), client, dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(Names()) {
		t.Error(entries, err)
	}
}
