package api

// Who looks at the app: the theme the family hub's gate passes on.

import (
	"net/http"
	"slices"
)

// themes are family-hub-theme's (frontend/theme/VERSION); the page falls back to the first one.
var themes = []string{"aurora", "light", "pastel"}

// viewer is the theme the family hub picked for the person, when Brick Tidy runs behind its gate, else null: the page
// then offers its own theme picker. Only cosmetic: behind the gate only the hub sets X-Hub-Theme.
func (s *Server) viewer(w http.ResponseWriter, r *http.Request) {
	var theme *string
	if wanted := r.Header.Get("X-Hub-Theme"); slices.Contains(themes, wanted) {
		theme = &wanted
	}
	writeJSON(w, http.StatusOK, map[string]*string{"theme": theme})
}
