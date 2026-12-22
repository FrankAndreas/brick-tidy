package api

// The catalog's routes: api/catalog.py, without the set identification.

import (
	"context"
	"net/http"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
)

type color struct {
	ID      int64   `json:"id"`
	Name    string  `json:"name"`
	RGB     *string `json:"rgb"`
	IsTrans int64   `json:"is_trans"`
}

func (s *Server) searchSets(w http.ResponseWriter, r *http.Request) {
	q, ok := queryParam(r, "q")
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "q: Field required")
		return
	}
	sets, err := catalog.SearchSets(r.Context(), s.DB, q)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sets)
}

func (s *Server) getSet(w http.ResponseWriter, r *http.Request) {
	set, err := catalog.GetSet(r.Context(), s.DB, r.PathValue("set_num"))
	switch {
	case err != nil:
		fail(w, r, err)
	case set == nil:
		writeDetail(w, http.StatusNotFound, "Set not found")
	default:
		writeJSON(w, http.StatusOK, set)
	}
}

func (s *Server) listColors(w http.ResponseWriter, r *http.Request) {
	colors, err := queryColors(r.Context(), s.DB, "SELECT id, name, rgb, is_trans FROM colors ORDER BY name")
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, colors)
}

// lookupColors are all colors by their id.
func lookupColors(ctx context.Context, q catalog.Querier) (map[int64]color, error) {
	colors, err := queryColors(ctx, q, "SELECT id, name, rgb, is_trans FROM colors")
	byID := make(map[int64]color, len(colors))
	for _, c := range colors {
		byID[c.ID] = c
	}
	return byID, err
}

func queryColors(ctx context.Context, q catalog.Querier, query string) ([]color, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	colors := []color{}
	for rows.Next() {
		var c color
		if err := rows.Scan(&c.ID, &c.Name, &c.RGB, &c.IsTrans); err != nil {
			return nil, err
		}
		colors = append(colors, c)
	}
	return colors, rows.Err()
}
