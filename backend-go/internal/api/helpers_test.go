package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend-go/internal/config"
	"github.com/frankandreas/brick-tidy/backend-go/internal/db"
	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
)

// client is conftest.py's: a fresh data folder with the fixture catalog, and the repository's frontend.
type client struct {
	t       *testing.T
	server  *Server
	handler http.Handler
	*services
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
	services := fakeServices(t, server)
	return &client{t: t, server: server, handler: server.Handler(), services: services}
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

// services are conftest.py's fake Brickognize, Brickognize sets and Rebrickable; tests may change what they answer.
type services struct {
	sync.Mutex
	url         string
	brickognize struct {
		status      int
		items, body string
	}
	brickognizeSets string
	rebrickable     map[string][]string // BrickLink ID to Rebrickable part numbers
	before          func()              // runs before each answer to a part request
}

func fakeServices(t *testing.T, server *Server) *services {
	s := &services{brickognizeSets: `[{"id": "1234-1", "name": "Test House", "type": "set", "score": 0.7}]`,
		rebrickable: map[string][]string{}}
	s.brickognize.status = 200
	s.brickognize.items = `[{"id": "3002", "name": "Brick 2 x 3", "type": "part", "score": 0.4},
		{"id": "3001", "name": "Brick 2 x 4", "type": "part", "score": 0.9},
		{"id": "fig-1", "name": "Some Minifig", "type": "fig", "score": 0.95}]`
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		s.Lock()
		before := s.before
		s.Unlock()
		if before != nil && r.URL.Path == "/predict/" {
			before()
		}
		s.Lock()
		defer s.Unlock()
		switch r.URL.Path {
		case "/predict/":
			if !strings.Contains(string(data), `name="query_image"`) {
				t.Error("no query_image")
			}
			w.WriteHeader(s.brickognize.status)
			if s.brickognize.body != "" {
				_, _ = io.WriteString(w, s.brickognize.body)
				return
			}
			_, _ = io.WriteString(w, `{"listing_id": "x", "items": `+s.brickognize.items+`}`)
		case "/predict/sets/":
			_, _ = io.WriteString(w, `{"items": `+s.brickognizeSets+`}`)
		default:
			results := []map[string]string{}
			for _, num := range s.rebrickable[r.URL.Query().Get("bricklink_id")] {
				results = append(results, map[string]string{"part_num": num})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		}
	}))
	t.Cleanup(fake.Close)
	s.url = fake.URL
	server.Recognizer = recognize.NewBrickognize(fake.URL + "/predict/")
	server.Sets = &recognize.SetIdentifier{Brickognize: recognize.NewBrickognizeSets(fake.URL + "/predict/sets/"),
		Threshold: 0.5}
	rebrickable := recognize.NewRebrickable("key")
	rebrickable.URL = fake.URL + "/api/v3/lego/parts/"
	server.Rebrickable = rebrickable
	return s
}

func (s *services) set(change func()) {
	s.Lock()
	defer s.Unlock()
	change()
}
