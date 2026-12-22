package recognize

// Brickognize: one crop per part request, or all photos of a set at once. Its part IDs follow BrickLink, which match
// Rebrickable for most common parts.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/standstill"
)

const (
	brickognizeTimeout = 30 * time.Second // without progress
	maxCandidates      = 5
	maxAnswer          = 16 << 20
)

// noRedirect keeps a request at the configured service.
func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Brickognize recognizes parts. It does not report a reliable color, so color is chosen during review.
type Brickognize struct {
	URL     string
	HTTP    *http.Client
	Timeout time.Duration
}

// NewBrickognize asks the part endpoint at url.
func NewBrickognize(url string) *Brickognize {
	return &Brickognize{URL: url, HTTP: noRedirect(), Timeout: brickognizeTimeout}
}

// Recognize gives the best part candidates for the crop.
func (b *Brickognize) Recognize(ctx context.Context, path string) ([]Candidate, error) {
	items, err := askBrickognize(ctx, b.HTTP, b.URL, b.Timeout, []string{path}, "part")
	if err != nil {
		return nil, err
	}
	candidates := make([]Candidate, len(items))
	for i, item := range items {
		candidates[i] = Candidate{PartNum: item.id, Name: item.name, Score: item.score, ImgURL: item.imgURL,
			Source: "brickognize"}
	}
	return candidates, nil
}

type item struct {
	id, name string
	score    float64
	imgURL   *string
}

// askBrickognize sends the photos and gives the best items of that kind, best first; equal scores stay in the order
// sent.
func askBrickognize(ctx context.Context, client *http.Client, to string, timeout time.Duration, paths []string,
	kind string) ([]item, error) {
	ctx, watch, stop := standstill.Start(ctx, timeout)
	defer stop()
	body, contentType, length, closeFiles, err := multipartBody(paths)
	if err != nil {
		return nil, err // our own file, not Brickognize
	}
	defer closeFiles()
	failed := func(why any) error { return &Error{fmt.Sprintf("Brickognize request failed: %v", why)} }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, watch.Reader(body))
	if err != nil {
		return nil, failed("the URL is not valid")
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = length
	resp, err := client.Do(req)
	if err != nil {
		// Without the URL, which is in the error's own text
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, failed(watch.Err(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, failed(resp.Status)
	}
	answer, err := io.ReadAll(io.LimitReader(watch.Reader(resp.Body), maxAnswer))
	if err != nil {
		return nil, failed(watch.Err(err))
	}
	var payload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if trimmed := bytes.TrimSpace(answer); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, failed("the answer is not a JSON object")
	}
	if err := json.Unmarshal(answer, &payload); err != nil {
		return nil, failed(err)
	}
	var items []item
	for _, fields := range payload.Items {
		id, ok := scalar(fields["id"])
		if !ok {
			continue
		}
		if raw, given := fields["type"]; given {
			var is string
			if json.Unmarshal(raw, &is) != nil || is != kind {
				continue
			}
		}
		found := item{id: id}
		found.name, _ = scalar(fields["name"])
		if text, ok := scalar(fields["score"]); ok {
			found.score, _ = strconv.ParseFloat(text, 64) // what is no number counts as 0
		}
		_ = json.Unmarshal(fields["img_url"], &found.imgURL) // nil for what is no string
		items = append(items, found)
	}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(b.score, a.score) })
	return items[:min(maxCandidates, len(items))], nil
}

// scalar is a string or number as Python's str writes it; ok is false for what Python takes as false (missing, null,
// "", 0, false) and for objects and lists.
func scalar(raw json.RawMessage) (string, bool) {
	text := string(raw)
	switch {
	case text == "" || text == "null" || text == "false" || text[0] == '{' || text[0] == '[':
		return "", false
	case text == "true":
		return "True", true
	case text[0] == '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return s, s != ""
	}
	n, err := strconv.ParseFloat(text, 64)
	return text, err != nil || n != 0
}

// contentType goes by the ending, as Python's.
func contentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	}
	return "image/jpeg"
}

// escapeFileName is how httpx writes a file name into a part's header.
var escapeFileName = strings.NewReplacer(`\`, `\\`, `"`, "%22", "\r", "%0D", "\n", "%0A")

// multipartBody is one query_image part per photo, read from the files as it is sent: no photo is held in memory.
func multipartBody(paths []string) (io.Reader, string, int64, func(), error) {
	var files []*os.File
	closeFiles := func() {
		for _, f := range files {
			f.Close()
		}
	}
	// The writer's output is taken after each part's header, so that the file can follow it
	var written bytes.Buffer
	writer := multipart.NewWriter(&written)
	var pieces []io.Reader
	var length int64
	take := func() {
		piece := bytes.Clone(written.Bytes())
		written.Reset()
		pieces = append(pieces, bytes.NewReader(piece))
		length += int64(len(piece))
	}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			closeFiles()
			return nil, "", 0, nil, err
		}
		files = append(files, f)
		info, err := f.Stat()
		if err != nil {
			closeFiles()
			return nil, "", 0, nil, err
		}
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="query_image"; filename="`+
			escapeFileName.Replace(filepath.Base(path))+`"`)
		header.Set("Content-Type", contentType(path))
		if _, err := writer.CreatePart(header); err != nil {
			closeFiles()
			return nil, "", 0, nil, err
		}
		take()
		pieces = append(pieces, io.LimitReader(f, info.Size()))
		length += info.Size()
	}
	if err := writer.Close(); err != nil {
		closeFiles()
		return nil, "", 0, nil, err
	}
	take()
	return io.MultiReader(pieces...), writer.FormDataContentType(), length, closeFiles, nil
}
