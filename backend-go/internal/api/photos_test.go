package api

// test_api.py's photo and detection tests, test_part_fallback.py's with a fallback, and what Go adds.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

var lightBluishGray = testimg.Color{169, 165, 160} // BGR of Rebrickable color 71

var madePhotos sync.Map

// photoBytes is make_photo_bytes: each photo is drawn once.
func photoBytes(t testing.TB, bricks ...testimg.Brick) []byte {
	t.Helper()
	once, _ := madePhotos.LoadOrStore(fmt.Sprint(bricks), sync.OnceValues(func() ([]byte, error) {
		return os.ReadFile(testimg.MakePhoto(t, filepath.Join(t.TempDir(), "photo.jpg"), bricks, testimg.Options{}))
	}))
	data, err := once.(func() ([]byte, error))()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// smallPhoto is a quick photo of one brick.
func smallPhoto(t testing.TB) []byte {
	t.Helper()
	path := testimg.MakePhoto(t, filepath.Join(t.TempDir(), "small.jpg"),
		[]testimg.Brick{{X: 120, Y: 90, W: 90, H: 45, Color: testimg.Red}}, testimg.Options{Width: 400, Height: 300})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

var redCloseUp = testimg.Brick{X: 40, Y: 40, W: 1500, H: 1100, Color: testimg.Red}

// part is one part of a form; a part with a file name is a file.
type part struct {
	name     string
	filename *string
	data     []byte
}

func file(name, filename string, data []byte) part { return part{name, &filename, data} }
func field(name, value string) part                { return part{name: name, data: []byte(value)} }

func form(t testing.TB, parts ...part) (body []byte, contentType string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for _, p := range parts {
		header := map[string][]string{"Content-Disposition": {`form-data; name="` + p.name + `"`}}
		if p.filename != nil {
			header["Content-Disposition"][0] += `; filename="` + *p.filename + `"`
			header["Content-Type"] = []string{"image/jpeg"}
		}
		w, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(p.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), writer.FormDataContentType()
}

func (c *client) postForm(target string, parts ...part) *httptest.ResponseRecorder {
	c.t.Helper()
	body, contentType := form(c.t, parts...)
	return c.do(http.MethodPost, target, string(body), "Content-Type", contentType)
}

func id(o object) string { return strconv.Itoa(int(o["id"].(float64))) }

// upload is test_api.py's; a nil image is the red close-up.
func (c *client) upload(project object, kind string, image []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	if image == nil {
		image = photoBytes(c.t, redCloseUp)
	}
	return c.postForm("/api/projects/"+id(project)+"/photos", file("file", "brick.jpg", image), field("kind", kind))
}

func (c *client) uploaded(project object, kind string, image []byte) object {
	c.t.Helper()
	w := c.upload(project, kind, image)
	if w.Code != 201 {
		c.t.Fatal(w.Code, w.Body.String())
	}
	return decode[object](c.t, w)
}

func list(v any) (objects []object) {
	for _, item := range v.([]any) {
		objects = append(objects, item.(object))
	}
	return objects
}

func pluck(objects []object, keys ...string) (values [][]any) {
	for _, o := range objects {
		row := make([]any, len(keys))
		for i, key := range keys {
			row[i] = o[key]
		}
		values = append(values, row)
	}
	return values
}

func (c *client) detection(project object) object {
	c.t.Helper()
	return list(c.uploaded(project, "build", nil)["detections"])[0]
}

func (c *client) list(target string) []object {
	c.t.Helper()
	w := c.get(target)
	if w.Code != 200 {
		c.t.Fatal(w.Code, w.Body.String())
	}
	return decode[[]object](c.t, w)
}

func (c *client) addPart(project object, body string) {
	c.t.Helper()
	expect(c.t, c.post("/api/projects/"+id(project)+"/parts", body), 201, "")
}

// files are all files of the photos and crops of a project.
func (c *client) files(project object) (names []string) {
	c.t.Helper()
	for _, dir := range []string{c.server.Config.PhotosDir(), c.server.Config.CropsDir()} {
		entries, err := os.ReadDir(filepath.Join(dir, id(project)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			c.t.Fatal(err)
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
	}
	// nothing is left of an upload's temporary file either
	entries, err := os.ReadDir(c.server.Config.PhotosDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		c.t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestUploadRecognizesAndSuggestsInSetCandidate(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	image := photoBytes(t, redCloseUp)
	photo := c.uploaded(project, "build", image)
	stored, err := os.ReadFile(filepath.Join(c.server.Config.DataDir, strings.TrimPrefix(photo["url"].(string), "/media/")))
	if err != nil || !bytes.Equal(stored, image) {
		t.Error(len(stored), err)
	}

	detections := list(photo["detections"])
	if len(detections) != 1 {
		t.Fatal(detections)
	}
	d := detections[0]
	if d["status"] != "pending" || d["low_confidence"] != false {
		t.Error(d["status"], d["low_confidence"])
	}
	candidates := list(d["candidates"])
	// Sorted by score, minifig results dropped.
	if got := pluck(candidates, "part_num", "in_set"); !reflect.DeepEqual(got, [][]any{{"3001", true}, {"3002", false}}) {
		t.Error(got)
	}
	var names []string
	for _, line := range list(candidates[0]["set_colors"]) {
		names = append(names, line["color_name"].(string))
	}
	slices.Sort(names)
	if !reflect.DeepEqual(slices.Compact(names), []string{"Light Bluish Gray", "Red"}) {
		t.Error(names)
	}
	// Red has the most bricks missing.
	if !reflect.DeepEqual(d["suggestion"], object{"part_num": "3001", "color_id": 4.0}) {
		t.Error(d["suggestion"])
	}
	if d["bbox"] != nil { // close-up: the whole photo is the crop
		t.Error(d["bbox"])
	}
	if got := c.get(d["crop_url"].(string)).Body.Bytes(); !bytes.Equal(got, image) {
		t.Error(len(got))
	}
}

func TestUploadWithSeveralBricksCreatesOneDetectionPerCrop(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	image := photoBytes(t, testimg.Brick{X: 100, Y: 100, W: 240, H: 120, Color: testimg.Red},
		testimg.Brick{X: 800, Y: 150, W: 120, H: 120, Color: testimg.Blue},
		testimg.Brick{X: 400, Y: 800, W: 360, H: 120, Color: testimg.Yellow})
	detections := list(c.uploaded(project, "pile", image)["detections"])
	if len(detections) != 3 {
		t.Fatal(len(detections))
	}
	crops := map[string]bool{}
	for _, d := range detections {
		url := d["crop_url"].(string)
		crops[url] = true
		if len(d["bbox"].([]any)) != 4 || !strings.HasPrefix(url, "/media/crops/"+id(project)+"/") {
			t.Error(d["bbox"], url)
		}
		expect(t, c.get(url), 200, "")
	}
	if len(crops) != 3 {
		t.Error(crops)
	}

	// Newest photo first, crops in reading order.
	later := c.detection(project)
	var listed, want []any
	for _, d := range c.list("/api/projects/" + id(project) + "/detections") {
		listed = append(listed, d["id"])
	}
	for _, d := range append([]object{later}, detections...) {
		want = append(want, d["id"])
	}
	if !reflect.DeepEqual(listed, want) {
		t.Error(listed, want)
	}
}

func TestPilePhotosMarkWantedBricks(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	pid := id(project)
	// Brickognize says 2x4 brick (3001) for every crop; the set has it in red and gray.
	image := photoBytes(t, testimg.Brick{X: 100, Y: 100, W: 240, H: 120, Color: testimg.Red},
		testimg.Brick{X: 800, Y: 150, W: 120, H: 120, Color: testimg.Blue})
	c.uploaded(project, "pile", image)
	c.uploaded(project, "build", nil)

	photos := c.list("/api/projects/" + pid + "/photos?kind=pile")
	if len(photos) != 1 {
		t.Fatal(len(photos))
	}
	photo := photos[0]
	if photo["kind"] != "pile" || !strings.HasPrefix(photo["url"].(string), "/media/photos/"+pid+"/") {
		t.Error(photo["kind"], photo["url"])
	}
	// red is wanted, blue isn't: there is no blue 2x4 in the set
	if got := pluck(list(photo["detections"]), "wanted"); !reflect.DeepEqual(got, [][]any{{true}, {false}}) {
		t.Error(got)
	}
	if photo["wanted"] != 1.0 {
		t.Error(photo["wanted"])
	}

	// Once every 2x4 brick is present, the red one is no longer wanted either.
	c.addPart(project, `{"part_num": "3001", "color_id": 4, "quantity": 4}`)
	c.addPart(project, `{"part_num": "3001", "color_id": 71}`)
	photo = c.list("/api/projects/" + pid + "/photos?kind=pile")[0]
	if got := pluck(list(photo["detections"]), "wanted"); !reflect.DeepEqual(got, [][]any{{false}, {false}}) {
		t.Error(got)
	}
	if photo["wanted"] != 0.0 {
		t.Error(photo["wanted"])
	}
	if n := len(c.list("/api/projects/" + pid + "/photos")); n != 2 {
		t.Error(n)
	}
}

func TestSuggestionFollowsMeasuredColor(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	for _, brick := range []struct {
		color   testimg.Color
		colorID float64
	}{{lightBluishGray, 71}, {testimg.Red, 4}} {
		image := photoBytes(t, testimg.Brick{X: 400, Y: 400, W: 300, H: 150, Color: brick.color})
		d := list(c.uploaded(project, "pile", image)["detections"])[0]
		if d["color"] == nil || !reflect.DeepEqual(d["suggestion"], object{"part_num": "3001", "color_id": brick.colorID}) {
			t.Error(d["color"], d["suggestion"])
		}
		lines := list(list(d["candidates"])[0]["set_colors"])
		if lines[0]["color_id"] != brick.colorID { // closest color first
			t.Error(lines[0])
		}
		if lines[0]["distance"].(float64) >= lines[1]["distance"].(float64) {
			t.Error(lines[0]["distance"], lines[1]["distance"])
		}
	}
}

func TestRedBrickIsNotWantedOnceAllRedOnesArePresent(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	c.addPart(project, `{"part_num": "3001", "color_id": 4, "quantity": 4}`)
	image := photoBytes(t, testimg.Brick{X: 400, Y: 400, W: 300, H: 150, Color: testimg.Red})
	d := list(c.uploaded(project, "pile", image)["detections"])[0]
	if d["suggestion"].(object)["color_id"] != 4.0 { // it still looks red
		t.Error(d["suggestion"])
	}
	if d["wanted"] != false { // the missing gray one does not match
		t.Error("wanted")
	}
}

func TestWithoutColorTheSuggestionPrefersAMissingColor(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	project := c.newProject()
	c.addPart(project, `{"part_num": "3001", "color_id": 4, "quantity": 4}`)
	// A plain photo: no brick to measure, recognized as a whole.
	d := list(c.uploaded(project, "pile", photoBytes(t))["detections"])[0]
	if d["color"] != nil || d["wanted"] != true ||
		!reflect.DeepEqual(d["suggestion"], object{"part_num": "3001", "color_id": 71.0}) {
		t.Error(d["color"], d["suggestion"], d["wanted"])
	}
}

func TestRejectsUnreadableImage(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	w := c.upload(project, "build", []byte("not really a jpeg"))
	expect(t, w, 415, "")
	if got := decode[object](t, w)["detail"].(string); !strings.HasPrefix(got, "Cannot read image ") ||
		!strings.HasSuffix(got, ".jpg") {
		t.Error(got)
	}
	if names := c.files(project); names != nil {
		t.Error(names)
	}
	expect(t, c.get("/api/projects/"+id(project)+"/detections"), 200, `[]`)
}

func TestBricklinkIdIsMappedToSetPartViaMoldRelationship(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	c.set(func() { c.brickognize.items = `[{"id": "3003a", "name": "Brick 2 x 2 (old mold)", "score": 0.8}]` })
	candidates := list(list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0]["candidates"])
	if len(candidates) != 1 || candidates[0]["in_set"] != true {
		t.Fatal(candidates)
	}
	if got := pluck(list(candidates[0]["set_colors"]), "part_num", "color_name"); !reflect.DeepEqual(got,
		[][]any{{"3003", "Black"}}) {
		t.Error(got)
	}
}

func TestUnknownBricklinkIdIsResolvedViaRebrickable(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	c.set(func() {
		c.rebrickable["3003old"] = []string{"3003"}
		c.brickognize.items = `[{"id": "3003old", "name": "Brick 2 x 2", "score": 0.8}]`
	})
	candidate := list(list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0]["candidates"])[0]
	if !reflect.DeepEqual(candidate["aliases"], []any{"3003"}) || candidate["in_set"] != true {
		t.Error(candidate)
	}
}

func TestSuggestionMapsToPrintedSetPart(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	c.set(func() { c.brickognize.items = `[{"id": "973", "name": "Torso", "score": 0.8}]` })
	d := list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0]
	if !reflect.DeepEqual(d["suggestion"], object{"part_num": "973c01", "color_id": 4.0}) {
		t.Error(d["suggestion"])
	}
}

func TestConfirmBuildDetectionThenReject(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	did := id(list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0])

	confirmed := decode[object](t, c.post("/api/detections/"+did+"/confirm",
		`{"part_num": "3001", "color_id": 4, "quantity": 2}`))
	if confirmed["status"] != "confirmed" ||
		!reflect.DeepEqual(confirmed["confirmed"], object{"part_num": "3001", "color_id": 4.0, "quantity": 2.0}) {
		t.Error(confirmed)
	}
	if got := c.missingMap(project["id"])[brick{"3001", 4}]; got != 2 {
		t.Error(got)
	}

	// Re-confirming replaces rather than adds.
	expect(t, c.post("/api/detections/"+did+"/confirm", `{"part_num": "3001", "color_id": 4}`), 200, "")
	if got := c.missingMap(project["id"])[brick{"3001", 4}]; got != 3 {
		t.Error(got)
	}
	if got := c.list("/api/projects/" + id(project) + "/parts")[0]["source"]; got != "build" {
		t.Error(got)
	}

	rejected := decode[object](t, c.post("/api/detections/"+did+"/reject", ""))
	if rejected["status"] != "rejected" || rejected["confirmed"] != nil {
		t.Error(rejected)
	}
	if got := c.missingMap(project["id"])[brick{"3001", 4}]; got != 4 {
		t.Error(got)
	}
}

func TestPileDetectionIsRecordedAsFound(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	did := id(list(c.uploaded(project, "pile", smallPhoto(t))["detections"])[0])
	expect(t, c.post("/api/detections/"+did+"/confirm", `{"part_num": "3001", "color_id": 71}`), 200, "")
	if got := c.list("/api/projects/" + id(project) + "/parts")[0]["source"]; got != "found" {
		t.Error(got)
	}
	if missing, ok := c.missingMap(project["id"])[brick{"3001", 71}]; ok {
		t.Error(missing)
	}
}

func TestListPendingDetections(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	first := id(list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0])
	c.uploaded(project, "build", smallPhoto(t))
	expect(t, c.post("/api/detections/"+first+"/reject", ""), 200, "")
	if got := c.list("/api/projects/" + id(project) + "/detections?status=pending"); len(got) != 1 {
		t.Error(got)
	}
	if got := decode[object](t, c.get("/api/projects/"+id(project)))["pending_reviews"]; got != 1.0 {
		t.Error(got)
	}
}

func TestRecognizerFailureStillCreatesReviewableDetection(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	c.set(func() { c.brickognize.status = 503 })
	d := list(c.uploaded(project, "build", smallPhoto(t))["detections"])[0]
	if !reflect.DeepEqual(d["candidates"], []any{}) || d["low_confidence"] != true ||
		d["error"] != "Brickognize request failed: 503 Service Unavailable" {
		t.Error(d)
	}
}

func TestRejectsNonImageUpload(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	w := c.postForm("/api/projects/"+id(project)+"/photos", file("file", "notes.txt", []byte("x")))
	expect(t, w, 415, `{"detail":"Unsupported image type .txt"}`)
	if names := c.files(project); names != nil {
		t.Error(names)
	}
}

// What the Python image answered to the same forms.
func TestUploadForms(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	photo := smallPhoto(t)
	target := "/api/projects/" + id(project) + "/photos"
	ok := file("file", "a.jpg", photo)
	for _, tc := range []struct {
		name   string
		target string
		parts  []part
		status int
		kind   string
	}{
		{"unknown project", "/api/projects/99/photos", []part{ok}, 404, ""},
		{"unknown project, bad suffix", "/api/projects/99/photos", []part{file("file", "a.gif", photo)}, 404, ""},
		{"unknown project, bad kind", "/api/projects/99/photos", []part{ok, field("kind", "x")}, 422, ""},
		{"unknown project, no file", "/api/projects/99/photos", nil, 422, ""},
		{"no project id", "/api/projects/abc/photos", []part{ok}, 422, ""},
		{"huge project id", "/api/projects/99999999999999999999/photos", []part{ok}, 500, ""},
		{"no file", target, []part{field("kind", "pile")}, 422, ""},
		{"file as text", target, []part{field("file", "abc")}, 422, ""},
		{"empty file input", target, []part{file("file", "", nil)}, 422, ""},
		{"kind other", target, []part{field("kind", "other"), ok}, 422, ""},
		{"kind as file", target, []part{ok, file("kind", "k.txt", []byte("pile"))}, 422, ""},
		{"empty file", target, []part{file("file", "a.jpg", nil)}, 415, ""},
		{"trailing dot", target, []part{file("file", "a.jpg.", photo)}, 415, ""},
		{"last file counts", target, []part{ok, file("file", "a.gif", photo)}, 415, ""},
		{"kind empty", target, []part{ok, field("kind", "")}, 201, "build"},
		{"kind after file", target, []part{ok, field("kind", "pile")}, 201, "pile"},
		{"last kind counts", target, []part{field("kind", "x"), ok, field("kind", "pile")}, 201, "pile"},
		{"no name", target, []part{file("file", "", photo)}, 201, "build"},
		{"other field", target, []part{ok, file("more", "b.gif", photo)}, 201, "build"},
	} {
		w := c.postForm(tc.target, tc.parts...)
		if w.Code != tc.status {
			t.Error(tc.name, w.Code, w.Body.String())
		} else if tc.status == 201 && decode[object](t, w)["kind"] != tc.kind {
			t.Error(tc.name, w.Body.String())
		}
	}
	whole, contentType := form(t, ok)
	for _, tc := range []struct {
		name, contentType, body string
		status                  int
		detail                  string
	}{
		{"no body", "", "", 422, ""},
		{"json", "application/json", `{"a":1}`, 422, ""},
		{"urlencoded", "application/x-www-form-urlencoded", "file=abc", 422, ""},
		{"empty", contentType, "", 422, ""},
		{"no boundary", "multipart/form-data", string(whole), 400, "Missing boundary in multipart."},
		{"wrong boundary", "multipart/form-data; boundary=YY", string(whole), 400, "Invalid multipart data."},
		{"garbage", contentType, "garbage", 400, "Invalid multipart data."},
		{"no closing boundary", contentType, string(whole[:len(whole)-70]), 422, ""},
		{"cut inside the file", contentType, string(whole[:200]), 422, ""},
	} {
		headers := []string{}
		if tc.contentType != "" {
			headers = []string{"Content-Type", tc.contentType}
		}
		w := c.do(http.MethodPost, target, tc.body, headers...)
		if tc.body != "" && tc.contentType == "" || w.Code != tc.status ||
			tc.detail != "" && w.Body.String() != `{"detail":"`+tc.detail+`"}` {
			t.Error(tc.name, w.Code, w.Body.String())
		}
	}
	big := field("kind", strings.Repeat("x", 1<<20+1))
	expect(t, c.postForm(target, ok, big), 400, `{"detail":"Part exceeded maximum size of 1024KB."}`)
}

func TestSuffixIsPythons(t *testing.T) {
	for name, want := range map[string]string{"a.tar.JPG": ".jpg", ".jpg": ".jpg", "noext": ".jpg", "x.jpg/": ".jpg",
		"dir.gif/x.png": ".png", "../../x.png": ".png", "a.jpg.": ".", "x.": ".", "..jpg": ".jpg", "..": ".jpg", ".": ".jpg",
		"a..jpg": ".jpg", "A.JPEG": ".jpeg", "a.gif/.": ".gif", "a.": ".", "": ".jpg", "x.png/..": ".jpg"} {
		if got := suffixOf(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

// Candidates as Python stored them before aliases, color and source existed keep their keys; a catalog color that is
// none has no distance.
func TestStoredCandidatesAreSentAsTheyAre(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	for _, query := range []string{
		`INSERT INTO photos (id, project_id, kind, path) VALUES (7, 1, 'pile', 'photos/1/a.jpg')`,
		`INSERT INTO detections (id, photo_id, crop_path, candidates, color) VALUES (9, 7, 'photos/1/a.jpg',` +
			` '[{"part_num": "3001", "name": "B", "score": 1.0, "extra": null}]', 'C91A09')`,
		`UPDATE colors SET rgb = 'nonsense' WHERE id = 71`,
	} {
		if _, err := c.server.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	w := c.get("/api/projects/" + id(project) + "/detections")
	want := `[{"id":9,"photo_id":7,"kind":"pile","crop_url":"/media/photos/1/a.jpg","bbox":null,"status":"pending",` +
		`"error":null,"low_confidence":false,"candidates":[{"part_num":"3001","name":"B","score":1.0,"extra":null,` +
		`"in_set":true,"set_colors":[{"part_num":"3001","color_id":4,"color_name":"Red","color_rgb":"C91A09",` +
		`"needed":4,"missing":4,"distance":0,"matches_photo":true},{"part_num":"3001","color_id":71,` +
		`"color_name":"Light Bluish Gray","color_rgb":"nonsense","needed":1,"missing":1,"distance":null,` +
		`"matches_photo":false}]}],"suggestion":{"part_num":"3001","color_id":4},"wanted":true,"color":"C91A09",` +
		`"confirmed":null}]`
	expect(t, w, 200, want)
}

// fallback is test_part_fallback.py's FakeFallback, or one that fails.
type fallback struct {
	sync.Mutex
	calls []map[string]string
	err   error
	panic bool
}

func (f *fallback) Recognize(_ context.Context, _ string, setParts map[string]string) ([]recognize.Candidate, error) {
	f.Lock()
	defer f.Unlock()
	f.calls = append(f.calls, setParts)
	if f.panic {
		panic("boom")
	}
	if f.err != nil {
		return nil, f.err
	}
	reason := "looks 2x2"
	return []recognize.Candidate{{PartNum: "3003", Name: setParts["3003"], Score: 0.9, Source: "claude", Reason: &reason}}, nil
}

// fallbackClient is test_part_fallback.py's fixture fallback_client, with its upload of kind "pile".
func fallbackClient(t *testing.T) (*client, object, *fallback) {
	t.Helper()
	c := newClient(t)
	f := &fallback{}
	c.server.Fallback = f
	return c, c.newProject(), f
}

func (c *client) fallbackUpload(project object) object {
	c.t.Helper()
	return list(c.uploaded(project, "pile", smallPhoto(c.t))["detections"])[0]
}

func TestConfidentBrickognizeDoesNotAskClaude(t *testing.T) {
	c, project, f := fallbackClient(t)
	d := c.fallbackUpload(project)
	if f.calls != nil || list(d["candidates"])[0]["source"] != "brickognize" {
		t.Error(f.calls, d["candidates"])
	}
}

func TestUnsureBrickognizeAsksClaudeWithSetParts(t *testing.T) {
	c, project, f := fallbackClient(t)
	c.set(func() { c.brickognize.items = `[{"id": "3001", "name": "Brick 2 x 4", "type": "part", "score": 0.2}]` })
	d := c.fallbackUpload(project)
	var parts []string
	for num := range f.calls[0] {
		parts = append(parts, num)
	}
	slices.Sort(parts)
	if !reflect.DeepEqual(parts, []string{"3001", "3003", "973c01"}) {
		t.Error(parts)
	}
	if got := pluck(list(d["candidates"]), "part_num", "source"); !reflect.DeepEqual(got,
		[][]any{{"3003", "claude"}, {"3001", "brickognize"}}) {
		t.Error(got)
	}
	if d["suggestion"].(object)["part_num"] != "3003" {
		t.Error(d["suggestion"])
	}
}

func TestBrickognizeDownClaudeAnswers(t *testing.T) {
	c, project, _ := fallbackClient(t)
	c.set(func() { c.brickognize.status = 503 })
	d := c.fallbackUpload(project)
	if d["error"] != nil || list(d["candidates"])[0]["part_num"] != "3003" {
		t.Error(d)
	}
}

func TestBothRecognizersFailing(t *testing.T) {
	c, project, f := fallbackClient(t)
	c.set(func() { c.brickognize.status = 503 })
	f.err = &recognize.Error{Message: "Claude is rate limited; try again later"}
	d := c.fallbackUpload(project)
	if d["error"] != "Brickognize request failed: 503 Service Unavailable; Claude is rate limited; try again later" {
		t.Error(d["error"])
	}
}

// Whatever fails after the photo is on disk, a crash included, no photo, crop or row stays.
func TestFailedUploadLeavesNoPhoto(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	two := photoBytes(t, testimg.Brick{X: 100, Y: 100, W: 240, H: 120, Color: testimg.Red},
		testimg.Brick{X: 800, Y: 150, W: 120, H: 120, Color: testimg.Blue})
	nothingLeft := func(name string) {
		t.Helper()
		if names := c.files(project); names != nil {
			t.Error(name, names)
		}
		expect(t, c.get("/api/projects/"+id(project)+"/photos"), 200, `[]`)
	}

	expect(t, c.upload(project, "build", []byte("not really a jpeg")), 415, "") // unreadable picture
	nothingLeft("unreadable")

	f := &fallback{err: errors.New("unplanned")}
	c.server.Fallback = f
	c.handler = c.server.Handler()
	c.set(func() { c.brickognize.status = 503 })
	expect(t, c.upload(project, "build", two), 500, "Internal Server Error")
	nothingLeft("unplanned error")

	f.panic = true
	expect(t, c.upload(project, "build", two), 500, "Internal Server Error")
	nothingLeft("panic")
	c.server.Fallback = nil

	if _, err := c.server.DB.Exec("CREATE TRIGGER full BEFORE INSERT ON detections BEGIN SELECT RAISE(ABORT, 'full'); END"); err != nil {
		t.Fatal(err)
	}
	expect(t, c.upload(project, "build", two), 500, "Internal Server Error")
	nothingLeft("transaction")
}

// A phone that leaves while its photo is still coming in leaves nothing behind.
func TestBodyThatEndsEarlyLeavesNothing(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		c.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	// the whole file and its boundary arrive, the rest never does
	body, contentType := form(t, file("file", "a.jpg", smallPhoto(t)))
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "POST /api/projects/%s/photos HTTP/1.1\r\nHost: x\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		id(project), contentType, len(body)+100)
	if _, err := conn.Write(body); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	<-done
	if names := c.files(project); names != nil {
		t.Error(names)
	}
	expect(t, c.get("/api/projects/"+id(project)+"/photos"), 200, `[]`)
}

func TestUploadFinishesWhenThePhoneLeaves(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	asked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.set(func() {
		c.before = func() {
			once.Do(func() { close(asked) })
			<-release
		}
	})
	done := make(chan struct{})
	var gone context.Context
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		gone = r.Context()
		c.handler.ServeHTTP(w, r)
	}))
	defer server.Close()

	body, contentType := form(t, file("file", "a.jpg", smallPhoto(t)))
	ctx, leave := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/projects/"+id(project)+"/photos",
		bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	left := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			err = fmt.Errorf("answered %s before the phone left", resp.Status)
			resp.Body.Close()
		}
		left <- err
	}()
	select {
	case <-asked: // Brickognize is working
	case err := <-left:
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		t.Fatal("Brickognize was never asked")
	}
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	select {
	case <-gone.Done(): // the server has noticed
	case <-time.After(10 * time.Second):
		t.Error("the server never noticed")
	}
	close(release)
	<-done

	photos := c.list("/api/projects/" + id(project) + "/photos")
	if len(photos) != 1 || len(list(photos[0]["detections"])) != 1 {
		t.Fatal(photos)
	}
	d := list(photos[0]["detections"])[0]
	if d["error"] != nil || len(list(d["candidates"])) != 2 {
		t.Error(d)
	}
	expect(t, c.get(photos[0]["url"].(string)), 200, "")
}

func TestTwoUploadsAtOnce(t *testing.T) {
	c := newClient(t)
	first, second := c.newProject(), c.newProject()
	// both are at Brickognize at the same time
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	c.set(func() {
		c.before = func() {
			arrived.Done()
			select {
			case <-both:
			case <-time.After(20 * time.Second):
				t.Error("the uploads did not overlap")
			}
		}
	})
	photo := smallPhoto(t)
	var wg sync.WaitGroup
	for _, project := range []object{first, second} {
		body, contentType := form(t, file("file", "a.jpg", photo))
		target := "/api/projects/" + id(project) + "/photos"
		wg.Go(func() {
			w := c.do(http.MethodPost, target, string(body), "Content-Type", contentType)
			if w.Code != 201 {
				t.Error(w.Code, w.Body.String())
			}
		})
	}
	wg.Wait()
	for _, project := range []object{first, second} {
		if got := c.list("/api/projects/" + id(project) + "/detections"); len(got) != 1 {
			t.Error(got)
		}
	}
}

func TestOddBrickognizeAnswers(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	photo := smallPhoto(t)

	c.set(func() { c.brickognize.body = "<html>Maintenance</html>" })
	d := list(c.uploaded(project, "build", photo)["detections"])[0]
	if message, _ := d["error"].(string); !strings.HasPrefix(message, "Brickognize request failed: ") {
		t.Error(d["error"])
	}

	c.set(func() { c.brickognize.body, c.brickognize.items = "", `[{"id": 3001, "score": null}]` })
	d = list(c.uploaded(project, "build", photo)["detections"])[0]
	candidate := list(d["candidates"])[0]
	if d["error"] != nil || candidate["part_num"] != "3001" || candidate["score"] != 0.0 || candidate["in_set"] != true ||
		d["low_confidence"] != true {
		t.Error(d)
	}
}

func TestAtMostFourRequestsAtOnce(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	var bricks []testimg.Brick
	for i := range 9 {
		bricks = append(bricks, testimg.Brick{X: 150 + 500*(i%3), Y: 150 + 350*(i/3), W: 200, H: 100, Color: testimg.Red})
	}
	var lock sync.Mutex
	var now, most int
	four := make(chan struct{})
	var once sync.Once
	c.set(func() {
		c.before = func() {
			lock.Lock()
			now++
			most = max(most, now)
			if now == 4 {
				once.Do(func() { close(four) })
			}
			lock.Unlock()
			select { // hold each request until four are there, and a moment for a fifth
			case <-four:
				time.Sleep(200 * time.Millisecond)
			case <-time.After(10 * time.Second):
			}
			lock.Lock()
			now--
			lock.Unlock()
		}
	})
	detections := list(c.uploaded(project, "pile", photoBytes(t, bricks...))["detections"])
	if len(detections) != 9 || most != 4 {
		t.Error(len(detections), most)
	}
}

func TestPhotosCanBeReadByOthersAndCutOffUploadsGo(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	body, contentType := form(t, file("file", "a.jpg", smallPhoto(t)))
	if w := c.do(http.MethodPost, "/api/projects/"+id(project)+"/photos", string(body), "Content-Type", contentType); w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	photos := c.server.Config.PhotosDir()
	saved, _ := filepath.Glob(filepath.Join(photos, "*", "*.jpg"))
	if len(saved) != 1 {
		t.Fatalf("photos %v", saved)
	}
	if info, err := os.Stat(saved[0]); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, error %v", info.Mode(), err)
	}
	cutOff := filepath.Join(photos, ".upload-123")
	if err := os.WriteFile(cutOff, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.server.RemoveCutOffUploads()
	if _, err := os.Stat(cutOff); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the cut-off upload is still there: %v", err)
	}
	if _, err := os.Stat(saved[0]); err != nil {
		t.Errorf("a saved photo is gone: %v", err)
	}
}
