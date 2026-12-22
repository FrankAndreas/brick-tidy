package recognize_test

// test_rebrickable.py, the recognizer tests of test_part_fallback.py, and Brickognize's part answers.

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
)

var setParts = map[string]string{"3003": "Brick 2 x 2", "3001": "Brick 2 x 4"}

func TestClaudePicksFromTheSetPartsAndListIsCached(t *testing.T) {
	var requests []map[string]any
	client := claude(t, "claude-opus-5-5", `[{"part_num": "3003", "confidence": 0.8, "reason": "2x2 studs"},
		{"part_num": "9999", "confidence": 0.5, "reason": "not in the list"}]`, "end_turn", &requests)
	crop := gray(t, filepath.Join(t.TempDir(), "crop.jpg"), 300, 200)
	got, err := (&recognize.AIParts{AI: client}).Recognize(t.Context(), crop, setParts)
	want := []recognize.Candidate{{PartNum: "3003", Name: "Brick 2 x 2", Score: 0.8, Source: "claude", Reason: text("2x2 studs")}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	if len(requests) != 1 {
		t.Fatal(len(requests))
	}
	block := requests[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if block["text"] != "Parts list:\n3001\tBrick 2 x 4\n3003\tBrick 2 x 2" ||
		!reflect.DeepEqual(block["cache_control"], map[string]any{"type": "ephemeral"}) {
		t.Error(block)
	}
}

func TestClaudeFailureBecomesRecognitionError(t *testing.T) {
	crop := gray(t, filepath.Join(t.TempDir(), "crop.jpg"), 300, 200)
	_, err := (&recognize.AIParts{AI: claude(t, "m", `[]`, "refusal", nil)}).Recognize(t.Context(), crop, setParts)
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) {
		t.Error(err)
	}
}

// The query_image part is as httpx sends it.
func TestBrickognizeRequest(t *testing.T) {
	for name, contentType := range map[string]string{"a.png": "image/png", "a.WEBP": "image/webp", "a.jpg": "image/jpeg",
		"a.jpeg": "image/jpeg"} {
		crop := gray(t, filepath.Join(t.TempDir(), name), 20, 10)
		url := server(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/predict/" || r.ContentLength <= 0 {
				t.Error(r.Method, r.URL, r.ContentLength)
			}
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Fatal(err)
			}
			reader := multipart.NewReader(r.Body, params["boundary"])
			part, err := reader.NextPart()
			if err != nil {
				t.Fatal(err)
			}
			if got := part.Header.Get("Content-Disposition"); got != `form-data; name="query_image"; filename="`+name+`"` {
				t.Error(got)
			}
			if got := part.Header.Get("Content-Type"); got != contentType {
				t.Error(got)
			}
			if data, err := io.ReadAll(part); err != nil || !strings.HasPrefix(string(data), "\xff\xd8\xff") {
				t.Error(len(data), err)
			}
			if _, err := reader.NextPart(); err != io.EOF {
				t.Error(err)
			}
			_, _ = io.WriteString(w, `{"items": []}`)
		})
		if got, err := recognize.NewBrickognize(url+"/predict/").Recognize(t.Context(), crop); err != nil || len(got) != 0 {
			t.Error(got, err)
		}
	}
}

func answer(t *testing.T, status int, body string) ([]recognize.Candidate, error) {
	t.Helper()
	url := server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	return recognize.NewBrickognize(url).Recognize(t.Context(), gray(t, filepath.Join(t.TempDir(), "c.jpg"), 20, 10))
}

func TestBrickognizeAnswers(t *testing.T) {
	got, err := answer(t, 200, `{"items": [{"id": 3001, "score": null}, {"id": "3002", "name": "n", "score": 0.5},
		{"id": "a", "score": 0.5, "img_url": "u"}, {"id": "b", "type": "set", "score": 1}, {"id": "c", "type": null},
		{"id": null}, {"score": 1}, {"id": "d", "score": 0.1}, {"id": "e", "score": 0.1}, {"id": "f", "score": 0.1}]}`)
	if err != nil {
		t.Fatal(err)
	}
	url := "u"
	want := []recognize.Candidate{
		{PartNum: "3002", Name: "n", Score: 0.5, Source: "brickognize"},
		{PartNum: "a", Score: 0.5, ImgURL: &url, Source: "brickognize"},
		{PartNum: "d", Score: 0.1, Source: "brickognize"},
		{PartNum: "e", Score: 0.1, Source: "brickognize"},
		{PartNum: "f", Score: 0.1, Source: "brickognize"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got, err := answer(t, 200, `{"other": 1}`); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
	for status, body := range map[int]string{200: "<html>", 503: "no", 302: "moved", 201: `[]`} {
		_, err := answer(t, status, body)
		var recognitionErr *recognize.Error
		if !errors.As(err, &recognitionErr) || !strings.HasPrefix(err.Error(), "Brickognize request failed: ") {
			t.Error(status, err)
		}
	}
}

func TestBrickognizeTimeLimitAndErrorsHoldNoPath(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	dir := t.TempDir()
	crop := gray(t, filepath.Join(dir, "c.jpg"), 20, 10)
	client := recognize.NewBrickognize(slow.URL)
	if client.Timeout != 30*time.Second || recognize.NewBrickognizeSets("").Timeout != 30*time.Second ||
		recognize.NewRebrickable("k").Timeout != 15*time.Second {
		t.Error(client.Timeout)
	}
	client.Timeout = 50 * time.Millisecond
	_, err := client.Recognize(t.Context(), crop)
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) || !strings.HasPrefix(err.Error(), "Brickognize request failed: ") ||
		strings.Contains(err.Error(), dir) {
		t.Error(err)
	}
	// a crop that can't be read is our fault, not Brickognize's
	_, err = client.Recognize(t.Context(), filepath.Join(dir, "gone.jpg"))
	if err == nil || errors.As(err, &recognitionErr) {
		t.Error(err)
	}
}

// rebrickable answers in turn; calls gets the requests.
func rebrickable(t *testing.T, calls *[]*http.Request, responses ...string) *recognize.RebrickableClient {
	t.Helper()
	client := recognize.NewRebrickable("secret")
	client.URL = server(t, func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r)
		response := responses[0]
		responses = responses[1:]
		if response == "503" {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, response)
	}) + "/api/v3/lego/parts/"
	return client
}

func TestLooksUpBricklinkIdAndCachesAnswer(t *testing.T) {
	var calls []*http.Request
	client := rebrickable(t, &calls, `{"results": [{"part_num": "6141"}]}`)
	d := fixtures(t)
	for range 2 { // the second time from the cache
		if got := client.PartsFor(t.Context(), d, "4073"); !reflect.DeepEqual(got, []string{"6141"}) {
			t.Error(got)
		}
	}
	if len(calls) != 1 || calls[0].URL.Query().Get("bricklink_id") != "4073" ||
		calls[0].Header.Get("Authorization") != "key secret" {
		t.Error(len(calls))
	}
}

func TestNoMatchIsCachedButFailuresAreNot(t *testing.T) {
	var calls []*http.Request
	client := rebrickable(t, &calls, `{"results": []}`, "503", "503")
	d := fixtures(t)
	for _, id := range []string{"x1", "x1", "x2", "x2"} {
		if got := client.PartsFor(t.Context(), d, id); got == nil || len(got) != 0 {
			t.Error(id, got)
		}
	}
	if len(calls) != 3 { // x1 once, x2 twice
		t.Error(len(calls))
	}
}

// Answers that are not what Rebrickable sends are not cached.
func TestOddRebrickableAnswers(t *testing.T) {
	var calls []*http.Request
	client := rebrickable(t, &calls, "<html>", `{"results": [{"name": "x"}]}`, `[]`, `{"results": null}`, `{}`)
	d := fixtures(t)
	for range 6 {
		if got := client.PartsFor(t.Context(), d, "a b&c"); got == nil || len(got) != 0 {
			t.Error(got)
		}
	}
	// no "results" is no match, which is cached
	if len(calls) != 5 || calls[0].URL.RawQuery != "bricklink_id=a+b%26c" {
		t.Error(len(calls), calls[0].URL.RawQuery)
	}
}
