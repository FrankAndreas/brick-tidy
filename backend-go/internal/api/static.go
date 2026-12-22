package api

// The frontend's files and the uploaded pictures: Starlette's StaticFiles, with main.py's AppFiles. Only these three
// folders are served, each through os.Root, so neither ".." nor a symlink leads out of one.

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
)

// contentTypes are those of Python's mimetypes for what the app serves; anything else is application/octet-stream.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".txt":         "text/plain; charset=utf-8",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".webp":        "image/webp",
	".ico":         "image/vnd.microsoft.icon",
	".woff2":       "font/woff2",
}

// files answers everything that is no API route, unknown paths and refused methods included.
func (s *Server) files(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeDetail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	dir, app := s.Config.FrontendDir, true
	rest := r.URL.Path
	if after, ok := strings.CutPrefix(rest, "/media/photos/"); ok {
		dir, app, rest = s.Config.PhotosDir(), false, after
	} else if after, ok := strings.CutPrefix(rest, "/media/crops/"); ok {
		dir, app, rest = s.Config.CropsDir(), false, after
	}
	// "a/../b", "a//b" and "a/" mean what they mean to Python's normpath; "." is the folder itself
	name := path.Clean(strings.TrimLeft(rest, "/"))

	root, err := os.OpenRoot(dir)
	if err != nil {
		notServed(w, r, err)
		return
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err == nil && info.IsDir() && app {
		// A folder is never listed; with an index.html it is that page, asked for with a slash
		name = path.Join(name, "index.html")
		if info, err = root.Stat(name); err == nil && !strings.HasSuffix(r.URL.Path, "/") {
			// The full address: a path starting "//" would otherwise name another server
			w.Header().Set("Location", "http://"+r.Host+r.URL.EscapedPath()+"/")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
	}
	// Opening a pipe would hang: only ordinary files are opened
	if err != nil || !info.Mode().IsRegular() {
		notServed(w, r, err)
		return
	}
	file, err := root.Open(name)
	if err != nil {
		notServed(w, r, err)
		return
	}
	defer file.Close()

	contentType, ok := contentTypes[strings.ToLower(path.Ext(name))]
	if !ok {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", etag(info))
	if app {
		// The browser asks every time and the ETag makes that cheap: it must not use an old index.html with a new
		// style.css after an update. Photos and crops don't change.
		w.Header().Set("Cache-Control", "no-cache")
	}
	// Starlette knows neither; ServeContent would answer them with 412
	r.Header.Del("If-Match")
	r.Header.Del("If-Unmodified-Since")
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func notServed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, fs.ErrPermission) {
		slog.Error("reading a file", "path", r.URL.Path, "error", err)
		writeDetail(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	writeDetail(w, http.StatusNotFound, "Not Found")
}

// etag is Starlette's: the MD5 of "<modification time as a float>-<size>". The same as Python's, so browsers keep
// their copies when the server changes.
func etag(info fs.FileInfo) string {
	modified := info.ModTime()
	// The conversion keeps the compiler from rounding only once, which Python doesn't
	seconds := float64(modified.Unix()) + float64(1e-9*float64(modified.Nanosecond()))
	text := strconv.FormatFloat(seconds, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	sum := md5.Sum([]byte(text + "-" + strconv.FormatInt(info.Size(), 10)))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}
