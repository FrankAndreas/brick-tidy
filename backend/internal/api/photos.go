package api

// Photo uploads and the review of what was found in them.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/frankandreas/brick-tidy/backend/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend/internal/match"
	"github.com/frankandreas/brick-tidy/backend/internal/memtrim"
	"github.com/frankandreas/brick-tidy/backend/internal/recognize"
	"github.com/frankandreas/brick-tidy/backend/internal/vision"
)

const recognitionWorkers = 4

var allowedSuffixes = []string{".jpg", ".jpeg", ".png", ".webp"}

type setColor struct {
	PartNum   string   `json:"part_num"`
	ColorID   int64    `json:"color_id"`
	ColorName string   `json:"color_name"`
	ColorRGB  *string  `json:"color_rgb"`
	Needed    int64    `json:"needed"`
	Missing   int64    `json:"missing"`
	Distance  *float64 `json:"distance"`
	Matches   bool     `json:"matches_photo"`
}

type suggestion struct {
	PartNum string `json:"part_num"`
	ColorID int64  `json:"color_id"`
}

type confirmed struct {
	PartNum  string `json:"part_num"`
	ColorID  int64  `json:"color_id"`
	Quantity int64  `json:"quantity"`
}

// detectionView is a detection as the API sends it.
type detectionView struct {
	ID            int64             `json:"id"`
	PhotoID       int64             `json:"photo_id"`
	Kind          string            `json:"kind"`
	CropURL       string            `json:"crop_url"`
	BBox          json.RawMessage   `json:"bbox"`
	Status        string            `json:"status"`
	Error         *string           `json:"error"`
	LowConfidence bool              `json:"low_confidence"`
	Candidates    []json.RawMessage `json:"candidates"`
	Suggestion    *suggestion       `json:"suggestion"`
	Wanted        bool              `json:"wanted"`
	Color         *string           `json:"color"`
	Confirmed     *confirmed        `json:"confirmed"`
}

// detection is a row of detections with its photo's kind and project.
type detection struct {
	id, photoID, projectID    int64
	kind, cropPath, status    string
	candidates                string
	bbox, errorMessage, color *string
}

const detectionSelect = "SELECT d.id, d.photo_id, p.project_id, p.kind, d.crop_path, d.status, d.candidates, d.bbox," +
	" d.error, d.color FROM detections d JOIN photos p ON p.id = d.photo_id"

// detections reads all rows before anything else is asked: there is one connection.
func (s *Server) detections(ctx context.Context, where string, args ...any) ([]detection, error) {
	rows, err := s.DB.QueryContext(ctx, detectionSelect+" "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []detection
	for rows.Next() {
		var d detection
		if err := rows.Scan(&d.id, &d.photoID, &d.projectID, &d.kind, &d.cropPath, &d.status, &d.candidates, &d.bbox,
			&d.errorMessage, &d.color); err != nil {
			return nil, err
		}
		found = append(found, d)
	}
	return found, rows.Err()
}

// mediaURL: paths are stored relative to DATA_DIR; photos/ and crops/ are served under /media.
func mediaURL(stored string) string { return "/media/" + stored }

func (s *Server) relative(file string) (string, error) {
	rel, err := filepath.Rel(s.Config.DataDir, file)
	return filepath.ToSlash(rel), err
}

// projectStatus is what serializing a project's detections needs.
type projectStatus struct {
	byPart map[string][]match.Item
	colors map[int64]color
}

func (s *Server) projectStatus(ctx context.Context, p project) (projectStatus, error) {
	items, err := match.Status(ctx, s.DB, p.ID, p.SetNum)
	if err != nil {
		return projectStatus{}, err
	}
	status := projectStatus{byPart: map[string][]match.Item{}}
	for _, item := range items {
		status.byPart[item.PartNum] = append(status.byPart[item.PartNum], item)
	}
	status.colors, err = lookupColors(ctx, s.DB)
	return status, err
}

// serialize is the detection plus, per candidate, the set's inventory lines it may match.
//
// A candidate matches its Rebrickable aliases (resolved at upload) or an equivalent part (mold variant, alternate,
// print), so a BrickLink ID still finds the Rebrickable part of the set. When the brick's color was measured, each line
// gets a color distance and lines are ordered by it. The suggestion is the best-scoring candidate in the set, in the
// closest color (without a measurement: the color with the most bricks missing). A detection is "wanted" when that part
// is still missing in a color that matches the photo (any color without a measurement).
func (s *Server) serialize(ctx context.Context, d detection, status projectStatus) (detectionView, error) {
	view := detectionView{ID: d.id, PhotoID: d.photoID, Kind: d.kind, CropURL: mediaURL(d.cropPath), Status: d.status,
		Error: d.errorMessage, Color: d.color, Candidates: []json.RawMessage{}}
	if d.bbox != nil && *d.bbox != "" {
		view.BBox = json.RawMessage(*d.bbox)
	}
	measured := ""
	if d.color != nil {
		measured = *d.color
	}
	var stored []json.RawMessage
	if err := json.Unmarshal([]byte(d.candidates), &stored); err != nil {
		return view, fmt.Errorf("candidates of detection %d: %w", d.id, err)
	}
	for i, raw := range stored {
		var cand struct {
			PartNum string   `json:"part_num"`
			Score   float64  `json:"score"`
			Aliases []string `json:"aliases"`
		}
		if err := json.Unmarshal(raw, &cand); err != nil {
			return view, fmt.Errorf("candidates of detection %d: %w", d.id, err)
		}
		if i == 0 {
			view.LowConfidence = cand.Score < s.Config.ConfidenceThreshold
		}
		// Candidates stored before aliases existed use their own ID.
		exact := cand.Aliases
		if len(exact) == 0 {
			exact = []string{cand.PartNum}
		}
		lines, err := s.setColors(ctx, exact, measured, status)
		if err != nil {
			return view, err
		}
		added, err := json.Marshal(struct {
			InSet     bool       `json:"in_set"`
			SetColors []setColor `json:"set_colors"`
		}{len(lines) > 0, lines})
		if err != nil {
			return view, err
		}
		// The stored object as it is, with the two keys at its end
		object := []byte(strings.TrimSpace(string(raw)))
		object = append(object[:len(object)-1], ',')
		view.Candidates = append(view.Candidates, append(object, added[1:]...))

		if view.Suggestion == nil && len(lines) > 0 {
			var best setColor
			if measured != "" {
				best = lines[0]
				view.Wanted = slices.ContainsFunc(lines, func(c setColor) bool { return c.Missing > 0 && c.Matches })
			} else {
				// The first of the best, as Python's max
				best = slices.MaxFunc(lines, func(a, b setColor) int { return better(a, b, exact) })
				view.Wanted = best.Missing > 0
			}
			view.Suggestion = &suggestion{best.PartNum, best.ColorID}
		}
	}
	if len(stored) == 0 {
		view.LowConfidence = true
	}

	var c confirmed
	err := s.DB.QueryRowContext(ctx, "SELECT part_num, color_id, quantity FROM project_parts WHERE detection_id = ?",
		d.id).Scan(&c.PartNum, &c.ColorID, &c.Quantity)
	if errors.Is(err, sql.ErrNoRows) {
		return view, nil
	}
	view.Confirmed = &c
	return view, err
}

// better orders lines by (missing > 0, the recognized part itself, how many are missing).
func better(a, b setColor, exact []string) int {
	rank := func(c setColor) (rank int) {
		if c.Missing > 0 {
			rank += 2
		}
		if slices.Contains(exact, c.PartNum) {
			rank++
		}
		return rank
	}
	if d := rank(a) - rank(b); d != 0 {
		return d
	}
	return int(max(-1, min(1, a.Missing-b.Missing)))
}

// setColors are the set's lines for those parts and their equivalents, matching colors first if one was measured.
func (s *Server) setColors(ctx context.Context, exact []string, measured string, status projectStatus) ([]setColor, error) {
	var partNums []string
	for _, alias := range exact {
		equivalents, err := catalog.Equivalents(ctx, s.DB, alias)
		if err != nil {
			return nil, err
		}
		for _, p := range equivalents {
			if !slices.Contains(partNums, p) {
				partNums = append(partNums, p)
			}
		}
	}
	lines := []setColor{}
	for _, partNum := range partNums {
		for _, item := range status.byPart[partNum] {
			line := setColor{PartNum: item.PartNum, ColorID: item.ColorID, Needed: item.Needed, Missing: item.Missing()}
			if c, ok := status.colors[item.ColorID]; ok {
				line.ColorName, line.ColorRGB = c.Name, c.RGB
			}
			if measured != "" && line.ColorRGB != nil && *line.ColorRGB != "" {
				// what is no color has no distance
				if distance := vision.ColorDistance(measured, *line.ColorRGB); !math.IsNaN(distance) {
					// round(x, 1) as Python: the exact binary value, halves to even
					rounded, _ := strconv.ParseFloat(strconv.FormatFloat(distance, 'f', 1, 64), 64)
					line.Distance, line.Matches = &rounded, rounded <= vision.MatchDistance
				}
			}
			lines = append(lines, line)
		}
	}
	if measured != "" {
		// Matching colors first; among them the recognized part before equivalents.
		key := func(c setColor) (notMatching, notExact int, distance float64) {
			distance = 1e9
			if c.Distance != nil {
				distance = *c.Distance
			}
			if !c.Matches {
				notMatching = 1
			}
			if !slices.Contains(exact, c.PartNum) {
				notExact = 1
			}
			return
		}
		slices.SortStableFunc(lines, func(a, b setColor) int {
			am, ae, ad := key(a)
			bm, be, bd := key(b)
			switch {
			case am != bm:
				return am - bm
			case ae != be:
				return ae - be
			case ad < bd:
				return -1
			case ad > bd:
				return 1
			}
			return 0
		})
	}
	return lines, nil
}

func (s *Server) serializeAll(ctx context.Context, found []detection, status projectStatus) ([]detectionView, error) {
	views := make([]detectionView, len(found))
	for i, d := range found {
		view, err := s.serialize(ctx, d, status)
		if err != nil {
			return nil, err
		}
		views[i] = view
	}
	return views, nil
}

// upload is an accepted photo, on disk and not yet in the database.
type upload struct {
	project project
	kind    string
	path    string
}

// RemoveCutOffUploads removes what uploads left behind that were running when the app was killed; for the start.
func (s *Server) RemoveCutOffUploads() {
	left, _ := filepath.Glob(filepath.Join(s.Config.PhotosDir(), ".upload-*"))
	for _, name := range left {
		if err := os.Remove(name); err != nil {
			slog.Warn("removing a cut-off upload", "error", err)
		}
	}
}

// uploadPhoto finds and recognizes the bricks of a photo. Once the photo has arrived, the work is finished and saved
// even if the phone has left.
func (s *Server) uploadPhoto(w http.ResponseWriter, r *http.Request) {
	defer memtrim.Soon()
	var temporary []string
	defer func() {
		for _, name := range temporary {
			_ = os.Remove(name) // gone already after the rename
		}
	}()
	parts, ok := readForm(w, r, func(p formPart) (*os.File, error) {
		if p.name != "file" {
			return nil, nil
		}
		// In photos/, so that the rename stays on one disk
		if err := os.MkdirAll(s.Config.PhotosDir(), 0o755); err != nil {
			return nil, err
		}
		f, err := os.CreateTemp(s.Config.PhotosDir(), ".upload-*")
		if err == nil {
			temporary = append(temporary, f.Name())
		}
		return f, err
	})
	if !ok {
		return
	}
	// The last value of a field counts
	var file, kindPart *formPart
	for i := range parts {
		switch parts[i].name {
		case "file":
			file = &parts[i]
		case "kind":
			kindPart = &parts[i]
		}
	}
	kind := "build"
	if kindPart != nil && !kindPart.emptyInput() && (kindPart.isFile || kindPart.text != "") {
		if kindPart.isFile || kindPart.text != "build" && kindPart.text != "pile" {
			writeDetail(w, http.StatusUnprocessableEntity, "kind: Input should be 'build' or 'pile'")
			return
		}
		kind = kindPart.text
	}
	switch {
	case file == nil || file.emptyInput() || !file.isFile && file.text == "":
		writeDetail(w, http.StatusUnprocessableEntity, "file: Field required")
		return
	case !file.isFile:
		writeDetail(w, http.StatusUnprocessableEntity, "file: Expected UploadFile")
		return
	}

	// The whole photo is here
	r = r.WithContext(context.WithoutCancel(r.Context()))
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	suffix := suffixOf(file.filename)
	if !slices.Contains(allowedSuffixes, suffix) {
		writeDetail(w, http.StatusUnsupportedMediaType, "Unsupported image type "+suffix)
		return
	}
	photoDir := filepath.Join(s.Config.PhotosDir(), strconv.FormatInt(p.ID, 10))
	if err := os.MkdirAll(photoDir, 0o755); err != nil {
		fail(w, r, err)
		return
	}
	photo := upload{project: p, kind: kind, path: filepath.Join(photoDir, uuidHex()+suffix)}
	// CreateTemp's files are the user's alone; Python's photos can be read by others too (a backup of the NAS)
	if err := errors.Join(os.Chmod(file.path, 0o644), os.Rename(file.path, photo.path)); err != nil {
		fail(w, r, err)
		return
	}
	saved := false
	defer func() { // also after a panic
		if !saved {
			s.removeUpload(photo)
			if s.projectGone(r.Context(), p.ID) { // the upload may have made its folders again
				s.removePictures(p.ID)
			}
		}
	}()

	photoID, err := s.process(r.Context(), photo)
	switch {
	case err != nil && s.projectGone(r.Context(), p.ID): // deleted meanwhile, and the photo with it
		writeDetail(w, http.StatusNotFound, "Project not found")
		return
	case errors.Is(err, vision.ErrUnreadable):
		writeDetail(w, http.StatusUnsupportedMediaType, err.Error())
		return
	case err != nil:
		fail(w, r, err)
		return
	}
	saved = true
	s.writeUploaded(w, r, photo, photoID)
}

func (s *Server) writeUploaded(w http.ResponseWriter, r *http.Request, photo upload, photoID int64) {
	ctx := r.Context()
	stored, err := s.relative(photo.path)
	if err != nil {
		fail(w, r, err)
		return
	}
	status, err := s.projectStatus(ctx, photo.project)
	if err != nil {
		fail(w, r, err)
		return
	}
	found, err := s.detections(ctx, "WHERE d.photo_id = ? ORDER BY d.id", photoID)
	if err != nil {
		fail(w, r, err)
		return
	}
	views, err := s.serializeAll(ctx, found, status)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		ID         int64           `json:"id"`
		Kind       string          `json:"kind"`
		URL        string          `json:"url"`
		Detections []detectionView `json:"detections"`
	}{photoID, photo.kind, mediaURL(stored), views})
}

func uuidHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])                      // never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80 // version 4
	return fmt.Sprintf("%x", b)
}

// projectGone says whether the project was deleted.
func (s *Server) projectGone(ctx context.Context, id int64) bool {
	_, err := findProject(ctx, s.DB, id)
	return errors.Is(err, sql.ErrNoRows)
}

// removeUpload removes the photo and its crops.
func (s *Server) removeUpload(photo upload) {
	cropsDir := filepath.Join(s.Config.CropsDir(), filepath.Base(filepath.Dir(photo.path)))
	stem := strings.TrimSuffix(filepath.Base(photo.path), filepath.Ext(photo.path))
	files := []string{photo.path}
	entries, err := os.ReadDir(cropsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("removing crops", "error", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stem+"_") && path.Ext(e.Name()) == ".jpg" {
			files = append(files, filepath.Join(cropsDir, e.Name()))
		}
	}
	for _, name := range files {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("removing a failed upload", "error", err)
		}
	}
}

// found is what was learned about one crop.
type found struct {
	candidates []recognize.Candidate
	message    string // why there are no candidates
	color      string // "" without one
}

// process detects the bricks, asks the recognizers and stores the photo with its detections.
func (s *Server) process(ctx context.Context, photo upload) (int64, error) {
	cropsDir := filepath.Join(s.Config.CropsDir(), strconv.FormatInt(photo.project.ID, 10))
	crops, err := vision.Detect(ctx, photo.path, cropsDir)
	if err != nil {
		return 0, err
	}
	var setParts map[string]string
	if s.Fallback != nil {
		if setParts, err = s.setPartNames(ctx, photo.project); err != nil {
			return 0, err
		}
	}
	results, err := s.recognizeAll(ctx, crops, setParts)
	if err != nil {
		return 0, err
	}
	// Map recognizer (BrickLink) IDs to Rebrickable part numbers once, here.
	for _, result := range results {
		for i := range result.candidates {
			c := &result.candidates[i]
			if c.Aliases, err = catalog.Aliases(ctx, s.DB, c.PartNum); err != nil {
				return 0, err
			}
			if len(c.Aliases) == 0 && s.Rebrickable != nil {
				c.Aliases = s.Rebrickable.PartsFor(ctx, s.DB, c.PartNum)
			}
		}
	}
	return s.store(ctx, photo, crops, results)
}

// setPartNames are the name of every part in the project's set, by number.
func (s *Server) setPartNames(ctx context.Context, p project) (map[string]string, error) {
	items, err := match.Status(ctx, s.DB, p.ID, p.SetNum)
	if err != nil {
		return nil, err
	}
	partNums := make([]string, len(items))
	for i, item := range items {
		partNums[i] = item.PartNum
	}
	names, err := lookupPartNames(ctx, s.DB, partNums)
	if err != nil {
		return nil, err
	}
	for _, num := range partNums {
		if _, ok := names[num]; !ok {
			names[num] = num
		}
	}
	return names, nil
}

// recognizeAll asks about four crops at a time: Brickognize takes about a second per crop.
func (s *Server) recognizeAll(ctx context.Context, crops []vision.Crop, setParts map[string]string) ([]found, error) {
	results := make([]found, len(crops))
	errs := make([]error, len(crops))
	var wg sync.WaitGroup
	slots := make(chan struct{}, recognitionWorkers)
	for i, crop := range crops {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				// A panic here would end the program, not only this request
				if p := recover(); p != nil {
					errs[i] = fmt.Errorf("recognition panicked: %v", p)
				}
				<-slots
			}()
			results[i], errs[i] = s.recognizeCrop(ctx, crop.Path, setParts)
		})
	}
	wg.Wait()
	return results, errors.Join(errs...)
}

// recognizeCrop measures the brick's color, which Brickognize does not report, and recognizes it.
func (s *Server) recognizeCrop(ctx context.Context, crop string, setParts map[string]string) (result found, err error) {
	if result.color, err = vision.MeasureColor(ctx, crop); err != nil {
		return result, err
	}
	var failed *recognize.Error
	result.candidates, err = s.Recognizer.Recognize(ctx, crop)
	if errors.As(err, &failed) {
		result.message = failed.Message
	} else if err != nil {
		return result, err
	}
	if s.Fallback == nil || len(result.candidates) > 0 && result.candidates[0].Score >= s.Config.ConfidenceThreshold {
		return result, nil
	}
	// Brickognize failed or is unsure: the AI picks from the set's parts.
	picked, err := s.Fallback.Recognize(ctx, crop, setParts)
	switch {
	case errors.As(err, &failed):
		if result.message != "" {
			result.message += "; "
		}
		result.message += failed.Message
	case err != nil:
		return result, err
	default:
		result.candidates, result.message = append(picked, result.candidates...), ""
	}
	return result, nil
}

// store writes the photo and its detections in one short transaction.
func (s *Server) store(ctx context.Context, photo upload, crops []vision.Crop, results []found) (int64, error) {
	photoPath, err := s.relative(photo.path)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	inserted, err := tx.ExecContext(ctx, "INSERT INTO photos (project_id, kind, path) VALUES (?, ?, ?)",
		photo.project.ID, photo.kind, photoPath)
	if err != nil {
		return 0, err
	}
	photoID, err := inserted.LastInsertId()
	if err != nil {
		return 0, err
	}
	for i, crop := range crops {
		cropPath, err := s.relative(crop.Path)
		if err != nil {
			return 0, err
		}
		var bbox *string
		if b := crop.BBox; b != nil {
			text := fmt.Sprintf("[%d, %d, %d, %d]", b.X, b.Y, b.W, b.H)
			bbox = &text
		}
		candidates := results[i].candidates
		if candidates == nil {
			candidates = []recognize.Candidate{}
		}
		encoded, err := json.Marshal(candidates)
		if err != nil {
			return 0, err
		}
		var message, measured *string
		if results[i].message != "" {
			message = &results[i].message
		}
		if results[i].color != "" {
			measured = &results[i].color
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO detections (photo_id, crop_path, bbox, candidates, error, color)"+
			" VALUES (?, ?, ?, ?, ?, ?)", photoID, cropPath, bbox, string(encoded), message, measured); err != nil {
			return 0, err
		}
	}
	return photoID, tx.Commit()
}

// filterParam reads an optional query parameter that must be one of the values.
func filterParam(w http.ResponseWriter, r *http.Request, name string, values ...string) (string, bool) {
	value, given := queryParam(r, name)
	if given && !slices.Contains(values, value) {
		writeDetail(w, http.StatusUnprocessableEntity,
			name+": Input should be one of '"+strings.Join(values, "', '")+"'")
		return "", false
	}
	return value, true
}

func (s *Server) listDetections(w http.ResponseWriter, r *http.Request) {
	status, ok := filterParam(w, r, "status", "pending", "confirmed", "rejected")
	if !ok {
		return
	}
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	where, args := "WHERE p.project_id = ?", []any{p.ID}
	if status != "" {
		where, args = where+" AND d.status = ?", append(args, status)
	}
	counted, err := s.projectStatus(ctx, p)
	if err != nil {
		fail(w, r, err)
		return
	}
	// Newest photo first; its crops in reading order.
	rows, err := s.detections(ctx, where+" ORDER BY d.photo_id DESC, d.id", args...)
	if err != nil {
		fail(w, r, err)
		return
	}
	views, err := s.serializeAll(ctx, rows, counted)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

type photoView struct {
	ID         int64           `json:"id"`
	Kind       string          `json:"kind"`
	URL        string          `json:"url"`
	CreatedAt  string          `json:"created_at"`
	Detections []detectionView `json:"detections"`
	Wanted     int             `json:"wanted"`
}

// listPhotos gives the photos, newest first, each with its detections for drawing boxes on the photo.
func (s *Server) listPhotos(w http.ResponseWriter, r *http.Request) {
	kind, ok := filterParam(w, r, "kind", "build", "pile")
	if !ok {
		return
	}
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	photos, err := s.photos(r.Context(), p, kind)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, photos)
}

func (s *Server) photos(ctx context.Context, p project, kind string) ([]photoView, error) {
	query, args := "SELECT id, kind, path, created_at FROM photos WHERE project_id = ?", []any{p.ID}
	if kind != "" {
		query, args = query+" AND kind = ?", append(args, kind)
	}
	rows, err := s.DB.QueryContext(ctx, query+" ORDER BY id DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	photos := []photoView{}
	for rows.Next() {
		var photo photoView
		var stored string
		if err := rows.Scan(&photo.ID, &photo.Kind, &stored, &photo.CreatedAt); err != nil {
			return nil, err
		}
		photo.URL = mediaURL(stored)
		photos = append(photos, photo)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	status, err := s.projectStatus(ctx, p)
	if err != nil {
		return nil, err
	}
	for i := range photos {
		found, err := s.detections(ctx, "WHERE d.photo_id = ? ORDER BY d.id", photos[i].ID)
		if err != nil {
			return nil, err
		}
		if photos[i].Detections, err = s.serializeAll(ctx, found, status); err != nil {
			return nil, err
		}
		for _, d := range photos[i].Detections {
			if d.Wanted && d.Status == "pending" {
				photos[i].Wanted++
			}
		}
	}
	return photos, nil
}

// detectionOr404 is the detection of that ID, or the answer why there is none.
func (s *Server) detectionOr404(w http.ResponseWriter, r *http.Request, id int64) (detection, bool) {
	found, err := s.detections(r.Context(), "WHERE d.id = ?", id)
	switch {
	case err != nil:
		fail(w, r, err)
	case len(found) == 0:
		writeDetail(w, http.StatusNotFound, "Detection not found")
	default:
		return found[0], true
	}
	return detection{}, false
}

func (s *Server) writeDetection(w http.ResponseWriter, r *http.Request, id int64) {
	d, ok := s.detectionOr404(w, r, id)
	if !ok {
		return
	}
	ctx := r.Context()
	p, err := findProject(ctx, s.DB, d.projectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	status, err := s.projectStatus(ctx, p)
	if err != nil {
		fail(w, r, err)
		return
	}
	view, err := s.serialize(ctx, d, status)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// confirmDetection records the brick as present: part of the build, or found in a pile.
func (s *Server) confirmDetection(w http.ResponseWriter, r *http.Request) {
	b, ok := readBody(w, r)
	if !ok {
		return
	}
	one := int64(1)
	partNum, colorID, quantity := b.text("part_num"), b.number("color_id", nil), b.number("quantity", &one)
	if quantity <= 0 {
		b.reject("quantity", "Input should be greater than 0")
	}
	if !b.ok(w) {
		return
	}
	id, ok := pathID(w, r, "detection_id")
	if !ok {
		return
	}
	d, ok := s.detectionOr404(w, r, id)
	if !ok {
		return
	}
	if b.tooBig {
		fail(w, r, errTooLarge)
		return
	}
	source := "found"
	if d.kind == "build" {
		source = "build"
	}
	err := s.review(r.Context(), d.id, "confirmed", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "INSERT INTO project_parts"+
			" (project_id, part_num, color_id, quantity, source, detection_id) VALUES (?, ?, ?, ?, ?, ?)",
			d.projectID, partNum, colorID, quantity, source, d.id)
		return err
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	s.writeDetection(w, r, d.id)
}

func (s *Server) rejectDetection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "detection_id")
	if !ok {
		return
	}
	d, ok := s.detectionOr404(w, r, id)
	if !ok {
		return
	}
	if err := s.review(r.Context(), d.id, "rejected", nil); err != nil {
		fail(w, r, err)
		return
	}
	s.writeDetection(w, r, d.id)
}

// review replaces what the detection added to the project with what add adds, and sets its status.
func (s *Server) review(ctx context.Context, id int64, status string, add func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	if _, err := tx.ExecContext(ctx, "DELETE FROM project_parts WHERE detection_id = ?", id); err != nil {
		return err
	}
	if add != nil {
		if err := add(tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE detections SET status = ? WHERE id = ?", status, id); err != nil {
		return err
	}
	return tx.Commit()
}
