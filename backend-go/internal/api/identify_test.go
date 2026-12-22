package api

// test_api.py's set identification tests, and what Go adds.

import (
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

func (c *client) identify(parts ...part) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.postForm("/api/sets/identify", parts...)
}

func TestIdentifySetFromPhotos(t *testing.T) {
	c := newClient(t)
	photo := photoBytes(t, testimg.Brick{X: 400, Y: 400, W: 300, H: 150, Color: testimg.Red})
	w := c.identify(file("files", "a.jpg", photo), file("files", "b.jpg", photo))
	expect(t, w, 200, "")
	body := decode[object](t, w)
	if got := pluck(list(body["candidates"]), "set_num", "name", "sources"); !reflect.DeepEqual(got,
		[][]any{{"1234-1", "Test House", []any{"brickognize"}}}) {
		t.Error(got)
	}
	if !reflect.DeepEqual(body["sources"], []any{"brickognize"}) || !reflect.DeepEqual(body["errors"], []any{}) {
		t.Error(body["sources"], body["errors"])
	}
}

func TestIdentifySetLimitsPhotoCount(t *testing.T) {
	c := newClient(t)
	var files []part
	for i := range 4 {
		files = append(files, file("files", string(rune('0'+i))+".jpg", smallPhoto(t)))
	}
	expect(t, c.identify(files...), 422, `{"detail":"Send at most 3 photos"}`)
}

// What the Python image answered to the same forms; the temporary folder is always removed.
func TestIdentifyForms(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	c := newClient(t)
	photo := smallPhoto(t)
	ok := file("files", "a.jpg", photo)
	empty := file("files", "", nil)
	for _, tc := range []struct {
		name   string
		parts  []part
		status int
	}{
		{"none", []part{field("kind", "x")}, 422},
		{"only an empty input", []part{empty}, 422},
		{"an empty input beside one", []part{ok, empty}, 200},
		{"an empty input beside three", []part{ok, ok, ok, empty}, 200},
		{"a text field", []part{ok, field("files", "abc")}, 422},
		{"an empty text field", []part{field("files", "")}, 422},
		// Without the AI nothing reads the pictures
		{"text", []part{file("files", "a.jpg", []byte("nope"))}, 200},
		{"txt", []part{file("files", "notes.txt", []byte("x"))}, 200},
		{"empty file", []part{file("files", "a.jpg", nil)}, 200},
		{"no name", []part{file("files", "", photo)}, 200},
	} {
		if w := c.identify(tc.parts...); w.Code != tc.status {
			t.Error(tc.name, w.Code, w.Body.String())
		}
	}
	expect(t, c.post("/api/sets/identify", "{}"), 422, "")
	expect(t, c.get("/api/sets/identify"), 404, `{"detail":"Set not found"}`)

	// With the AI, an unsure Brickognize has the pictures read
	c.set(func() { c.brickognizeSets = `[]` })
	aiClient := ai.NewClaude("k", "m", c.url)
	c.server.Sets = &recognize.SetIdentifier{Brickognize: recognize.NewBrickognizeSets(c.url + "/predict/sets/"),
		AI: &recognize.AISets{AI: aiClient}, Threshold: 0.5}
	w := c.identify(file("files", "a.jpg", []byte("nope")))
	expect(t, w, 415, `{"detail":"Cannot read image 0.jpg"}`)

	entries, err := os.ReadDir(temp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "identify-") {
			t.Error("left behind", e.Name())
		}
	}
}
