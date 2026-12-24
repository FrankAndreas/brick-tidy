package api

// Projects and the parts known to be present.

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/frankandreas/brick-tidy/backend/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend/internal/match"
)

type project struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	SetNum    string `json:"set_num"`
	CreatedAt string `json:"created_at"`
}

// projectSummary is a project as the API sends it; Set is null once the catalog no longer has it.
type projectSummary struct {
	project
	Set            *catalog.Set `json:"set"`
	PartsNeeded    int64        `json:"parts_needed"`
	PartsPresent   int64        `json:"parts_present"`
	PartsMissing   int64        `json:"parts_missing"`
	PendingReviews int64        `json:"pending_reviews"`
}

// partLine is one inventory line of a project, with names and pictures.
type partLine struct {
	PartNum   string  `json:"part_num"`
	PartName  string  `json:"part_name"`
	ColorID   int64   `json:"color_id"`
	ColorName string  `json:"color_name"`
	ColorRGB  *string `json:"color_rgb"`
	ImgURL    *string `json:"img_url"`
	Needed    int64   `json:"needed"`
	Present   int64   `json:"present"`
	Missing   int64   `json:"missing"`
}

// projectPart is a row of project_parts.
type projectPart struct {
	ID          int64  `json:"id"`
	ProjectID   int64  `json:"project_id"`
	PartNum     string `json:"part_num"`
	ColorID     int64  `json:"color_id"`
	Quantity    int64  `json:"quantity"`
	Source      string `json:"source"`
	DetectionID *int64 `json:"detection_id"`
	CreatedAt   string `json:"created_at"`
}

const (
	projectColumns = "id, name, set_num, created_at"
	partColumns    = "id, project_id, part_num, color_id, quantity, source, detection_id, created_at"
)

// projectOr404 is the project the path names, or the answer why there is none.
func (s *Server) projectOr404(w http.ResponseWriter, r *http.Request) (project, bool) {
	id, ok := pathID(w, r, "project_id")
	if !ok {
		return project{}, false
	}
	p, err := findProject(r.Context(), s.DB, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeDetail(w, http.StatusNotFound, "Project not found")
	case err != nil:
		fail(w, r, err)
	}
	return p, err == nil
}

func findProject(ctx context.Context, q catalog.Querier, id int64) (p project, err error) {
	err = q.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id = ?", id).
		Scan(&p.ID, &p.Name, &p.SetNum, &p.CreatedAt)
	return p, err
}

func summarize(ctx context.Context, q catalog.Querier, p project) (projectSummary, error) {
	summary := projectSummary{project: p}
	items, err := match.Status(ctx, q, p.ID, p.SetNum)
	if err != nil {
		return summary, err
	}
	for _, item := range items {
		summary.PartsNeeded += item.Needed
		summary.PartsPresent += min(item.Present, item.Needed)
		summary.PartsMissing += item.Missing()
	}
	if summary.Set, err = catalog.GetSet(ctx, q, p.SetNum); err != nil {
		return summary, err
	}
	err = q.QueryRowContext(ctx, "SELECT COUNT(*) FROM detections d JOIN photos p ON p.id = d.photo_id"+
		" WHERE p.project_id = ? AND d.status = 'pending'", p.ID).Scan(&summary.PendingReviews)
	return summary, err
}

// writeProject answers with the project and its counts.
func (s *Server) writeProject(w http.ResponseWriter, r *http.Request, status int, p project) {
	summary, err := summarize(r.Context(), s.DB, p)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, status, summary)
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	summaries, err := s.summaries(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summaries)
}

func (s *Server) summaries(ctx context.Context) ([]projectSummary, error) {
	// All projects first: there is one connection, and counting one needs it
	projects, err := s.projects(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make([]projectSummary, len(projects))
	for i, p := range projects {
		if summaries[i], err = summarize(ctx, s.DB, p); err != nil {
			return nil, err
		}
	}
	return summaries, nil
}

func (s *Server) projects(ctx context.Context) ([]project, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+projectColumns+" FROM projects ORDER BY created_at DESC, id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var projects []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.ID, &p.Name, &p.SetNum, &p.CreatedAt); err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	b, ok := readBody(w, r)
	if !ok {
		return
	}
	setNum, name := b.text("set_num"), b.optionalText("name")
	if !b.ok(w) {
		return
	}
	ctx := r.Context()
	setNum = catalog.NormalizeSetNum(setNum)
	set, err := catalog.GetSet(ctx, s.DB, setNum)
	if err != nil {
		fail(w, r, err)
		return
	}
	inventory, err := catalog.Inventory(ctx, s.DB, setNum)
	if err != nil {
		fail(w, r, err)
		return
	}
	if set == nil || len(inventory) == 0 {
		writeDetail(w, http.StatusUnprocessableEntity,
			"Set "+setNum+" has no inventory. Is the Rebrickable catalog imported?")
		return
	}
	if name == nil || *name == "" {
		name = &set.Name
	}
	result, err := s.DB.ExecContext(ctx, "INSERT INTO projects (name, set_num) VALUES (?, ?)", *name, setNum)
	if err != nil {
		fail(w, r, err)
		return
	}
	id, err := result.LastInsertId()
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := findProject(ctx, s.DB, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	s.writeProject(w, r, http.StatusCreated, p)
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.projectOr404(w, r); ok {
		s.writeProject(w, r, http.StatusOK, p)
	}
}

// deleteProject removes the project with its photos and crops; their rows go with the project's. Once begun, it is
// finished even if the client leaves.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", p.ID); err != nil {
		fail(w, r, err)
		return
	}
	s.removePictures(p.ID)
	noContent(w)
}

// removePictures removes the photos and crops of a project that is gone. No later project gets its ID.
func (s *Server) removePictures(projectID int64) {
	for _, dir := range []string{s.Config.PhotosDir(), s.Config.CropsDir()} {
		if err := os.RemoveAll(filepath.Join(dir, strconv.FormatInt(projectID, 10))); err != nil {
			slog.Warn("removing a deleted project's pictures", "error", err)
		}
	}
}

func (s *Server) projectInventory(w http.ResponseWriter, r *http.Request) { s.writeLines(w, r, false) }

func (s *Server) projectMissing(w http.ResponseWriter, r *http.Request) { s.writeLines(w, r, true) }

func (s *Server) writeLines(w http.ResponseWriter, r *http.Request, onlyMissing bool) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	items, err := match.Status(ctx, s.DB, p.ID, p.SetNum)
	if err != nil {
		fail(w, r, err)
		return
	}
	if onlyMissing {
		items = slices.DeleteFunc(items, func(i match.Item) bool { return i.Missing() == 0 })
	}
	lines, err := partLines(ctx, s.DB, items, p.SetNum)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, lines)
}

func partLines(ctx context.Context, q catalog.Querier, items []match.Item, setNum string) ([]partLine, error) {
	partNums := make([]string, len(items))
	for i, item := range items {
		partNums[i] = item.PartNum
	}
	names, err := lookupPartNames(ctx, q, partNums)
	if err != nil {
		return nil, err
	}
	colors, err := lookupColors(ctx, q)
	if err != nil {
		return nil, err
	}
	images, err := lookupPartImages(ctx, q, setNum)
	if err != nil {
		return nil, err
	}
	lines := make([]partLine, len(items))
	for i, item := range items {
		line := partLine{PartNum: item.PartNum, PartName: item.PartNum, ColorID: item.ColorID,
			ColorName: strconv.FormatInt(item.ColorID, 10), Needed: item.Needed, Present: item.Present,
			Missing: item.Missing()}
		if name, ok := names[item.PartNum]; ok {
			line.PartName = name
		}
		if c, ok := colors[item.ColorID]; ok {
			line.ColorName, line.ColorRGB = c.Name, c.RGB
		}
		if url, ok := images[partColor{item.PartNum, item.ColorID}]; ok {
			line.ImgURL = &url
		}
		lines[i] = line
	}
	return lines, nil
}

// lookupPartNames are the catalog's names of those parts it knows.
func lookupPartNames(ctx context.Context, q catalog.Querier, partNums []string) (map[string]string, error) {
	partNums = slices.Compact(slices.Sorted(slices.Values(partNums)))
	names := map[string]string{}
	if len(partNums) == 0 {
		return names, nil
	}
	args := make([]any, len(partNums))
	for i, num := range partNums {
		args[i] = num
	}
	rows, err := q.QueryContext(ctx, "SELECT part_num, name FROM parts WHERE part_num IN (?"+
		strings.Repeat(", ?", len(args)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var num, name string
		if err := rows.Scan(&num, &name); err != nil {
			return nil, err
		}
		names[num] = name
	}
	return names, rows.Err()
}

type partColor struct {
	part  string
	color int64
}

// lookupPartImages are Rebrickable's element pictures for the parts of a set, those of its minifigs included.
func lookupPartImages(ctx context.Context, q catalog.Querier, setNum string) (map[partColor]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT part_num, color_id, img_url FROM inventory_parts WHERE img_url IS NOT NULL"+
		" AND inventory_id IN (SELECT id FROM inventories WHERE set_num = ?"+
		"   UNION SELECT i.id FROM inventories i JOIN inventory_minifigs m ON m.fig_num = i.set_num"+
		"   WHERE m.inventory_id IN (SELECT id FROM inventories WHERE set_num = ?))", setNum, setNum)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	images := map[partColor]string{}
	for rows.Next() {
		var key partColor
		var url string
		if err := rows.Scan(&key.part, &key.color, &url); err != nil {
			return nil, err
		}
		images[key] = url
	}
	return images, rows.Err()
}

func scanPart(row interface{ Scan(...any) error }) (p projectPart, err error) {
	err = row.Scan(&p.ID, &p.ProjectID, &p.PartNum, &p.ColorID, &p.Quantity, &p.Source, &p.DetectionID, &p.CreatedAt)
	return p, err
}

func (s *Server) listParts(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	parts, err := s.parts(r.Context(), p.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, parts)
}

func (s *Server) parts(ctx context.Context, projectID int64) ([]projectPart, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+partColumns+" FROM project_parts WHERE project_id = ?"+
		" ORDER BY id DESC", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parts := []projectPart{}
	for rows.Next() {
		p, err := scanPart(rows)
		if err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	return parts, rows.Err()
}

func (s *Server) addPart(w http.ResponseWriter, r *http.Request) {
	b, ok := readBody(w, r)
	if !ok {
		return
	}
	one := int64(1)
	partNum, colorID, quantity := b.text("part_num"), b.number("color_id", nil), b.number("quantity", &one)
	if quantity <= 0 {
		b.reject("quantity", "Input should be greater than 0")
	}
	source := "build"
	if _, given := b.fields["source"]; given {
		source = b.text("source")
		if source != "build" && source != "found" {
			b.reject("source", "Input should be 'build' or 'found'")
		}
	}
	if !b.ok(w) {
		return
	}
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	if b.tooBig {
		fail(w, r, errTooLarge)
		return
	}
	ctx := r.Context()
	result, err := s.DB.ExecContext(ctx, "INSERT INTO project_parts (project_id, part_num, color_id, quantity, source)"+
		" VALUES (?, ?, ?, ?, ?)", p.ID, partNum, colorID, quantity, source)
	if err != nil {
		fail(w, r, err)
		return
	}
	id, err := result.LastInsertId()
	if err != nil {
		fail(w, r, err)
		return
	}
	part, err := scanPart(s.DB.QueryRowContext(ctx, "SELECT "+partColumns+" FROM project_parts WHERE id = ?", id))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, part)
}

// deletePart doesn't look the project up first, as Python: a part of another or of no project is "Part not found".
func (s *Server) deletePart(w http.ResponseWriter, r *http.Request) {
	projectID, ok := pathID(w, r, "project_id")
	if !ok {
		return
	}
	partID, ok := pathID(w, r, "part_id")
	if !ok {
		return
	}
	result, err := s.DB.ExecContext(r.Context(), "DELETE FROM project_parts WHERE id = ? AND project_id = ?",
		partID, projectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	switch deleted, err := result.RowsAffected(); {
	case err != nil:
		fail(w, r, err)
	case deleted == 0:
		writeDetail(w, http.StatusNotFound, "Part not found")
	default:
		noContent(w)
	}
}
