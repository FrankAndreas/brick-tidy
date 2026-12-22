package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// put writes a file below the data folder.
func (c *client) put(name, content string) {
	c.t.Helper()
	file := filepath.Join(c.server.Config.DataDir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func TestStaticFilesAnswer304AndRanges(t *testing.T) {
	c := newClient(t)
	c.put("photos/1/a.jpg", "0123456789")
	when := time.Date(2026, 3, 4, 5, 6, 7, 500_000_000, time.UTC)
	if err := os.Chtimes(filepath.Join(c.server.Config.DataDir, "photos/1/a.jpg"), when, when); err != nil {
		t.Fatal(err)
	}
	w := c.get("/media/photos/1/a.jpg")
	expect(t, w, 200, "0123456789")
	// Python's ETag for this time and size (md5 of "1772600767.5-10"): browsers keep their copies across the switch
	etag, modified := `"093464f38778cfd395a6c98280c485e3"`, "Wed, 04 Mar 2026 05:06:07 GMT"
	if h := w.Header(); h.Get("ETag") != etag || h.Get("Last-Modified") != modified || h.Get("Accept-Ranges") != "bytes" ||
		h.Get("Content-Length") != "10" || h.Get("Cache-Control") != "" {
		t.Error(h)
	}
	for _, url := range []string{"/media/photos/1/a.jpg", "/app.js", "/"} {
		first := c.get(url)
		tag, date := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
		if tag == "" || date == "" {
			t.Fatal(url, first.Header())
		}
		for _, condition := range [][]string{{"If-None-Match", tag}, {"If-None-Match", "W/" + tag},
			{"If-None-Match", `"x", ` + tag}, {"If-None-Match", "*"}, {"If-Modified-Since", date},
			{"If-Modified-Since", "Mon, 01 Jan 2035 00:00:00 GMT"}} {
			w := c.get(url, condition...)
			if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("ETag") != tag ||
				w.Header().Get("Cache-Control") != first.Header().Get("Cache-Control") {
				t.Error(url, condition, w.Code, w.Header())
			}
		}
		for _, condition := range [][]string{{"If-None-Match", `"x"`}, {"If-None-Match", `"x"`, "If-Modified-Since", date},
			{"If-Modified-Since", "Mon, 01 Jan 2001 00:00:00 GMT"}, {"If-Match", `"x"`},
			{"If-Unmodified-Since", "Mon, 01 Jan 2001 00:00:00 GMT"}} {
			expect(t, c.get(url, condition...), 200, first.Body.String())
		}
	}
	w = c.get("/media/photos/1/a.jpg", "Range", "bytes=2-4")
	expect(t, w, 206, "234")
	if got := w.Header().Get("Content-Range"); got != "bytes 2-4/10" {
		t.Error(got)
	}
	expect(t, c.get("/media/photos/1/a.jpg", "Range", "bytes=-3"), 206, "789")
	expect(t, c.get("/media/photos/1/a.jpg", "Range", "bytes=2-4", "If-Range", etag), 206, "234")
	expect(t, c.get("/media/photos/1/a.jpg", "Range", "bytes=2-4", "If-Range", `"x"`), 200, "0123456789")
	expect(t, c.get("/media/photos/1/a.jpg", "Range", "bytes=99-"), 416, "")
	w = c.do("HEAD", "/media/photos/1/a.jpg", "")
	expect(t, w, 200, "")
	if w.Body.Len() != 0 || w.Header().Get("Content-Length") != "10" {
		t.Error(w.Header())
	}
}

func TestFoldersAreNotListed(t *testing.T) {
	c := newClient(t)
	c.put("photos/1/a.jpg", "a")
	c.put("crops/1/a.jpg", "a")
	for _, url := range []string{"/media", "/media/", "/media/photos", "/media/photos/", "/media/photos/1",
		"/media/photos/1/", "/media/crops/", "/media/crops/1/", "/theme", "/theme/", "/theme/fonts", "/theme/fonts/",
		"/nope", "/nope/", "/APP.js", "/app.js/x", "/media/photos/1/a.jpg/x", "/app.js%00", "/media/photos/%00",
		"/" + strings.Repeat("a", 300), "/%ff", "/theme%5Ctheme.css"} {
		expect(t, c.get(url), 404, `{"detail":"Not Found"}`)
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "OPTIONS"} {
		for _, url := range []string{"/", "/app.js", "/nope", "/media/photos/1/a.jpg"} {
			expect(t, c.do(method, url, ""), 405, `{"detail":"Method Not Allowed"}`)
		}
	}
}

func TestTheDatabaseIsNotReachable(t *testing.T) {
	c := newClient(t)
	c.put("photos/1/a.jpg", "a")
	c.put("crops/1/a.jpg", "a")
	photos := filepath.Join(c.server.Config.DataDir, "photos")
	for name, target := range map[string]string{
		"1/db.jpg":   "../../brick_tidy.sqlite3",
		"1/abs.jpg":  c.server.Config.DBPath(),
		"outside":    "..",
		"1/link.jpg": "a.jpg",
	} {
		if err := os.Symlink(target, filepath.Join(photos, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, url := range []string{"/media/photos/../brick_tidy.sqlite3", "/media/photos/%2e%2e/brick_tidy.sqlite3",
		"/media/photos/%2E%2E%2Fbrick_tidy.sqlite3", "/media/photos/..%2fbrick_tidy.sqlite3",
		"/media/photos/1/../../brick_tidy.sqlite3", "/media/crops/../brick_tidy.sqlite3", "/media/photos/1/db.jpg",
		"/media/photos/1/abs.jpg", "/media/photos/outside/brick_tidy.sqlite3", "/brick_tidy.sqlite3",
		"/../brick_tidy.sqlite3", "/media/photos/../../app.js", "/media/photos/../crops/1/a.jpg", "/..",
		"/../app.js", "/%2e%2e/app.js", "/%2fetc/passwd", "/media/photos/%2Fetc/passwd", "/media/crops/../../etc/passwd"} {
		w := c.get(url)
		if w.Code == 200 || strings.Contains(w.Body.String(), "SQLite format") {
			t.Error(url, w.Code)
		}
	}
	expect(t, c.get("/media/photos/1/link.jpg"), 200, "a")
}

// Paths Python's static files take although they aren't tidy.
func TestUntidyPathsAsPython(t *testing.T) {
	c := newClient(t)
	c.put("photos/1/a.jpg", "a")
	app := c.get("/app.js").Body.String()
	for _, url := range []string{"/app.js/", "/app.js//", "//app.js", "/./app.js", "/theme/../app.js",
		"/nope/../app.js", "/media/../app.js", "/app%2ejs"} {
		expect(t, c.get(url), 200, app)
	}
	for _, url := range []string{"//", "/?x=1", "/index.html/"} {
		expect(t, c.get(url), 200, c.get("/index.html").Body.String())
	}
	expect(t, c.get("/media/photos//1/a.jpg"), 200, "a")
	// A folder with an index.html is asked for with a slash; the redirect names this server
	w := c.get("//evil.test/..")
	if w.Code != 307 || w.Header().Get("Location") != "http://example.com//evil.test/../" {
		t.Error(w.Code, w.Header())
	}
}

func TestContentTypes(t *testing.T) {
	c := newClient(t)
	for url, want := range map[string]string{
		"/":                               "text/html; charset=utf-8",
		"/app.js":                         "text/javascript; charset=utf-8",
		"/sw.js":                          "text/javascript; charset=utf-8",
		"/style.css":                      "text/css; charset=utf-8",
		"/manifest.webmanifest":           "application/manifest+json",
		"/theme/fonts/nunito-latin.woff2": "font/woff2",
		"/icon.svg":                       "image/svg+xml",
		"/icon-192.png":                   "image/png",
		"/theme/fonts/OFL.txt":            "text/plain; charset=utf-8",
		"/theme/VERSION":                  "application/octet-stream",
	} {
		if got := c.get(url).Header().Get("Content-Type"); got != want {
			t.Errorf("%s: %q", url, got)
		}
	}
	for name, want := range map[string]string{"a.jpg": "image/jpeg", "b.jpeg": "image/jpeg", "c.png": "image/png",
		"d.webp": "image/webp", "e.PNG": "image/png", "noext": "application/octet-stream",
		"x.html": "text/html; charset=utf-8"} {
		c.put("photos/1/"+name, "<p>x</p>")
		c.put("crops/1/"+name, "<p>x</p>")
		for _, url := range []string{"/media/photos/1/" + name, "/media/crops/1/" + name} {
			if got := c.get(url).Header().Get("Content-Type"); got != want {
				t.Errorf("%s: %q", url, got)
			}
		}
	}
}
