package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend-go/internal/db"
)

func TestStatusSaysWhetherTheCatalogIsLoaded(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "brick_tidy.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	handler := (&Server{DB: d}).Handler()
	status := func() string {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
			t.Error(w.Code, w.Header())
		}
		return w.Body.String()
	}
	if got := status(); got != `{"catalog_loaded":false}` {
		t.Error(got)
	}
	if _, err := catalog.ImportDirectory(t.Context(), d, "../catalog/testdata/fixtures"); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != `{"catalog_loaded":true}` {
		t.Error(got)
	}
}
