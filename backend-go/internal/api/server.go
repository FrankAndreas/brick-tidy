// Package api is the HTTP API: the routes of the Python backend, with its status codes and JSON.
package api

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend-go/internal/config"
	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
)

// Server holds what the routes work on.
type Server struct {
	Config config.Config
	DB     *sql.DB
	// The services asked about photos. Fallback (the AI) and Rebrickable are nil when off.
	Recognizer  recognize.Parts
	Fallback    recognize.PartFallback
	Sets        recognize.Sets
	Rebrickable recognize.Rebrickable
}

// route is one of the API's paths; "{name}" stands for one segment, read with r.PathValue.
type route struct {
	method, pattern string
	handle          http.HandlerFunc
}

var placeholder = regexp.MustCompile(`\{(\w+)\}`)

// Handler answers the requests. http.ServeMux isn't used: it redirects untidy paths, answers HEAD for GET routes and
// words its own 404 and 405. As in Python, whatever no route takes, another method included, goes to the files.
func (s *Server) Handler() http.Handler {
	routes := []route{
		{"GET", "/api/status", s.status},
		{"GET", "/api/sets", s.searchSets},
		{"POST", "/api/sets/identify", s.identifySet},
		{"GET", "/api/sets/{set_num}", s.getSet},
		{"GET", "/api/colors", s.listColors},
		{"GET", "/api/viewer", s.viewer},
		{"GET", "/api/projects", s.listProjects},
		{"POST", "/api/projects", s.createProject},
		{"GET", "/api/projects/{project_id}", s.getProject},
		{"DELETE", "/api/projects/{project_id}", s.deleteProject},
		{"GET", "/api/projects/{project_id}/inventory", s.projectInventory},
		{"GET", "/api/projects/{project_id}/missing", s.projectMissing},
		{"GET", "/api/projects/{project_id}/parts", s.listParts},
		{"POST", "/api/projects/{project_id}/parts", s.addPart},
		{"DELETE", "/api/projects/{project_id}/parts/{part_id}", s.deletePart},
		{"POST", "/api/projects/{project_id}/photos", s.uploadPhoto},
		{"GET", "/api/projects/{project_id}/detections", s.listDetections},
		{"GET", "/api/projects/{project_id}/photos", s.listPhotos},
		{"POST", "/api/detections/{detection_id}/confirm", s.confirmDetection},
		{"POST", "/api/detections/{detection_id}/reject", s.rejectDetection},
	}
	patterns := make([]*regexp.Regexp, len(routes))
	for i, route := range routes {
		patterns[i] = regexp.MustCompile("^" + placeholder.ReplaceAllString(route.pattern, "(?P<$1>[^/]+)") + "$")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i, route := range routes {
			if r.Method != route.method {
				continue
			}
			match := patterns[i].FindStringSubmatch(r.URL.Path)
			if match == nil {
				continue
			}
			for j, name := range patterns[i].SubexpNames()[1:] {
				r.SetPathValue(name, match[j+1])
			}
			route.handle(w, r)
			return
		}
		s.files(w, r)
	})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	loaded, err := catalog.Loaded(r.Context(), s.DB)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"catalog_loaded": loaded})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		slog.Error("encoding an answer", "error", err)
		internalError(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body) // the client has left
}

// writeDetail answers as FastAPI's HTTPException: {"detail": "..."}.
func writeDetail(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

// noContent is Python's 204, which names the JSON type too.
func noContent(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// fail answers an error nobody planned for, as Python does: 500 with a plain text.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	internalError(w)
}

func internalError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte("Internal Server Error"))
}
