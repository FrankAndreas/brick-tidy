package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend-go/internal/config"
	"github.com/frankandreas/brick-tidy/backend-go/internal/db"
)

// client is conftest.py's: a fresh data folder with the fixture catalog, and the repository's frontend.
type client struct {
	t       *testing.T
	server  *Server
	handler http.Handler
}

func newClient(t *testing.T) *client {
	t.Helper()
	cfg := config.Config{DataDir: t.TempDir(), FrontendDir: "../../../frontend", ConfidenceThreshold: 0.5}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := catalog.ImportDirectory(t.Context(), d, "../catalog/testdata/fixtures"); err != nil {
		t.Fatal(err)
	}
	server := &Server{Config: cfg, DB: d}
	return &client{t: t, server: server, handler: server.Handler()}
}

// do sends a request; headers come as name, value pairs. A body is JSON unless a header says otherwise.
func (c *client) do(method, target, body string, headers ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, reader)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, r)
	return w
}

func (c *client) get(target string, headers ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodGet, target, "", headers...)
}

func (c *client) post(target, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPost, target, body)
}

// decode reads an answer's JSON.
func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body.String(), err)
	}
	return value
}

type object = map[string]any

// expect compares status and, unless want is empty, the body.
func expect(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if w.Code != status || (want != "" && w.Body.String() != want) {
		t.Errorf("got %d %q, want %d %q", w.Code, w.Body.String(), status, want)
	}
}

// newProject is test_api.py's fixture "project".
func (c *client) newProject() object {
	c.t.Helper()
	w := c.post("/api/projects", `{"set_num": "1234"}`)
	if w.Code != 201 {
		c.t.Fatal(w.Code, w.Body.String())
	}
	return decode[object](c.t, w)
}
