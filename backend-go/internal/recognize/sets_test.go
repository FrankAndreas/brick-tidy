package recognize_test

// test_set_identifier.py

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
	"github.com/frankandreas/brick-tidy/backend-go/internal/db"
	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
)

// gray writes a plain gray photo.
func gray(t *testing.T, path string, width, height int) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, width, height))
	for i := range img.Pix {
		img.Pix[i] = color.Gray{Y: 200}.Y
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func photos(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	return []string{gray(t, filepath.Join(dir, "photo0.jpg"), 80, 60), gray(t, filepath.Join(dir, "photo1.jpg"), 80, 60)}
}

func server(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s.URL
}

// brickognize is the sets endpoint; seen gets the number of photos of each request.
func brickognize(t *testing.T, status int, items string, seen *[]int) *recognize.BrickognizeSets {
	t.Helper()
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if seen != nil {
			*seen = append(*seen, strings.Count(string(body), `name="query_image"`))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"items": `+items+`}`)
	})
	return recognize.NewBrickognizeSets(url + "/predict/sets/")
}

// claude is a Claude client with a server that returns a canned answer and keeps the requests.
func claude(t *testing.T, model, candidates, stopReason string, requests *[]map[string]any) *ai.Claude {
	t.Helper()
	var lock sync.Mutex
	url := server(t, func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		lock.Lock()
		if requests != nil {
			*requests = append(*requests, request)
		}
		lock.Unlock()
		text, _ := json.Marshal(`{"candidates": ` + candidates + `}`)
		_, _ = io.WriteString(w, `{"stop_reason": "`+stopReason+`", "content": [{"type": "text", "text": `+string(text)+`}]}`)
	})
	return ai.NewClaude("sk-test", model, url)
}

// fakeAI stands in for an AI provider: it records the questions and returns canned candidates.
type fakeAI struct {
	requests   []string
	candidates string
	err        error
}

func (f *fakeAI) Name() string  { return "infomaniak" }
func (f *fakeAI) Model() string { return "fake" }
func (f *fakeAI) AskJSON(_ context.Context, system string, _ []ai.Block, _ json.RawMessage) (json.RawMessage, error) {
	f.requests = append(f.requests, system)
	if f.err != nil {
		return nil, f.err
	}
	return json.RawMessage(`{"candidates": [` + f.candidates + `]}`), nil
}

func candidate(setNum string, confidence string) string {
	return `{"set_num": "` + setNum + `", "name": "x", "confidence": ` + confidence + `, "evidence": "number on the box"}`
}

func text(s string) *string { return &s }

func TestBrickognizeSendsAllPhotosAndKeepsSetsOnly(t *testing.T) {
	var seen []int
	identifier := brickognize(t, 200, `[
		{"id": "5678", "name": "Car", "type": "set", "score": 0.3},
		{"id": "1234-1", "name": "House", "type": "set", "score": 0.8},
		{"id": "fig-1", "name": "Fig", "type": "fig", "score": 0.9}]`, &seen)
	got, err := identifier.Identify(t.Context(), photos(t))
	want := []recognize.SetGuess{{SetNum: "1234-1", Score: 0.8, Source: "brickognize"},
		{SetNum: "5678-1", Score: 0.3, Source: "brickognize"}}
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(seen, []int{2}) {
		t.Error(got, err, seen)
	}
}

func TestBrickognizeFailureRaises(t *testing.T) {
	_, err := brickognize(t, 503, `[]`, nil).Identify(t.Context(), photos(t))
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) || !strings.HasPrefix(err.Error(), "Brickognize request failed: ") {
		t.Error(err)
	}
}

func TestClaudeRequestAndParsing(t *testing.T) {
	dir := t.TempDir()
	paths := []string{gray(t, filepath.Join(dir, "photo0.jpg"), 4000, 3000), gray(t, filepath.Join(dir, "photo1.jpg"), 800, 600)}
	var requests []map[string]any
	client := claude(t, "claude-opus-5-5", `[`+candidate("1234", "1.4")+
		`, {"set_num": "5678-1", "name": "x", "confidence": 0.2, "evidence": ""}]`, "end_turn", &requests)
	got, err := (&recognize.AISets{AI: client}).Identify(t.Context(), paths)
	want := []recognize.SetGuess{{SetNum: "1234-1", Score: 1, Source: "claude", Evidence: text("number on the box")},
		{SetNum: "5678-1", Score: 0.2, Source: "claude"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	if len(requests) != 1 {
		t.Fatal(len(requests))
	}
	request := requests[0]
	format := request["output_config"].(map[string]any)["format"].(map[string]any)
	if request["model"] != "claude-opus-5-5" || request["fallbacks"] != "default" || format["type"] != "json_schema" {
		t.Error(request["model"], request["fallbacks"], format["type"])
	}
	content := request["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var images []map[string]any
	for _, block := range content {
		if b := block.(map[string]any); b["type"] == "image" {
			images = append(images, b)
		}
	}
	if len(images) != 2 {
		t.Fatal(len(images))
	}
	data, err := base64.StdEncoding.DecodeString(images[0]["source"].(map[string]any)["data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || max(decoded.Width, decoded.Height) != 1568 { // 4000 px phone photo downscaled
		t.Error(decoded.Width, decoded.Height, err)
	}
}

func TestClaudeRefusalRaises(t *testing.T) {
	_, err := (&recognize.AISets{AI: claude(t, "m", `[]`, "refusal", nil)}).Identify(t.Context(), photos(t))
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) || !strings.Contains(err.Error(), "declined") {
		t.Error(err)
	}
}

func TestClaudeConnectionErrorRaises(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	client := ai.NewClaude("sk-test", "claude-opus-5-5", gone.URL)
	client.RetryWait = time.Millisecond
	_, err := (&recognize.AISets{AI: client}).Identify(t.Context(), photos(t))
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) || !strings.Contains(err.Error(), "reach") {
		t.Error(err)
	}
}

// fixtures is conftest.py's db: the fixture catalog.
func fixtures(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "brick_tidy.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := catalog.ImportDirectory(t.Context(), d, "../catalog/testdata/fixtures"); err != nil {
		t.Fatal(err)
	}
	return d
}

func identify(t *testing.T, brickognize *recognize.BrickognizeSets, fake *fakeAI) recognize.SetResult {
	t.Helper()
	identifier := &recognize.SetIdentifier{Brickognize: brickognize, Threshold: 0.5}
	if fake != nil {
		identifier.AI = &recognize.AISets{AI: fake}
	}
	result, err := identifier.Identify(t.Context(), fixtures(t), photos(t))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func setNums(result recognize.SetResult) (nums []string) {
	for _, c := range result.Candidates {
		nums = append(nums, c.SetNum)
	}
	return nums
}

func TestConfidentBrickognizeResultSkipsAi(t *testing.T) {
	fake := &fakeAI{candidates: candidate("5678-1", "0.9")}
	result := identify(t, brickognize(t, 200, `[{"id": "1234-1", "type": "set", "score": 0.8}]`, nil), fake)
	if !reflect.DeepEqual(setNums(result), []string{"1234-1"}) || result.Candidates[0].Name != "Test House" ||
		!reflect.DeepEqual(result.Sources, []string{"brickognize"}) || fake.requests != nil {
		t.Errorf("%+v %v", result, fake.requests)
	}
}

func TestUnsureBrickognizeAsksAiAndMerges(t *testing.T) {
	fake := &fakeAI{candidates: candidate("5678-1", "0.9") + "," + candidate("1234-1", "0.4") + "," +
		candidate("9999-1", "0.8")} // not in the catalog
	result := identify(t, brickognize(t, 200, `[{"id": "1234-1", "type": "set", "score": 0.3}]`, nil), fake)
	if !reflect.DeepEqual(setNums(result), []string{"5678-1", "1234-1"}) {
		t.Fatal(setNums(result))
	}
	first, second := result.Candidates[0], result.Candidates[1]
	if first.Score != 0.9 || !reflect.DeepEqual(first.Sources, []string{"infomaniak"}) || second.Score != 0.4 ||
		!reflect.DeepEqual(second.Sources, []string{"infomaniak", "brickognize"}) ||
		second.Evidence == nil || *second.Evidence != "number on the box" {
		t.Errorf("%+v", result.Candidates)
	}
	if !reflect.DeepEqual(result.Sources, []string{"brickognize", "infomaniak"}) {
		t.Error(result.Sources)
	}
}

func TestUnknownBrickognizeSetsCountAsNothingFound(t *testing.T) {
	fake := &fakeAI{candidates: candidate("5678-1", "0.9")}
	result := identify(t, brickognize(t, 200, `[{"id": "9999-1", "type": "set", "score": 0.9}]`, nil), fake)
	if !reflect.DeepEqual(setNums(result), []string{"5678-1"}) {
		t.Error(setNums(result))
	}
}

func TestBrickognizeDownFallsBackToAi(t *testing.T) {
	result := identify(t, brickognize(t, 503, `[]`, nil), &fakeAI{candidates: candidate("1234", "0.9")})
	if !reflect.DeepEqual(setNums(result), []string{"1234-1"}) || !reflect.DeepEqual(result.Sources, []string{"infomaniak"}) ||
		len(result.Errors) == 0 || !strings.Contains(result.Errors[0], "Brickognize") {
		t.Errorf("%+v", result)
	}
}

func TestWithoutAiOnlyBrickognizeIsUsed(t *testing.T) {
	result := identify(t, brickognize(t, 503, `[]`, nil), nil)
	encoded, _ := json.Marshal(result)
	if !strings.HasPrefix(string(encoded), `{"candidates":[],"sources":[],"errors":["`) || len(result.Errors) != 1 {
		t.Error(string(encoded))
	}
}

func TestAiErrorIsReportedNotRaised(t *testing.T) {
	result := identify(t, brickognize(t, 503, `[]`, nil), &fakeAI{err: &ai.Error{Message: "Infomaniak AI is rate limited"}})
	if len(result.Candidates) != 0 || len(result.Sources) != 0 ||
		result.Errors[len(result.Errors)-1] != "Infomaniak AI is rate limited" {
		t.Errorf("%+v", result)
	}
}

// What Brickognize's set answers may look like beside what is expected.
func TestOddSetAnswers(t *testing.T) {
	got, err := brickognize(t, 200, `[{"id": 10, "score": null}, {"id": "20-2"}, {"id": 0, "score": 1}, {"id": "", "score": 1},
		{"id": "30", "type": null, "score": 1}, {"id": "40", "score": 0.5}, {"id": "50", "score": 0.5}]`, nil).
		Identify(t.Context(), photos(t))
	var nums []string
	for _, g := range got {
		nums = append(nums, g.SetNum)
	}
	if err != nil || !reflect.DeepEqual(nums, []string{"40-1", "50-1", "10-1", "20-2"}) {
		t.Error(nums, err)
	}
}
