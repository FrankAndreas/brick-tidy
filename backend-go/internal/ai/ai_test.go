package ai_test

// test_ai_provider.py. The Claude tests of test_set_identifier.py and test_part_fallback.py are in internal/recognize.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
	"github.com/frankandreas/brick-tidy/backend-go/internal/config"
	"github.com/frankandreas/brick-tidy/backend-go/internal/recognize"
	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

const answerJSON = `{"candidates": [{"set_num": "1234", "name": "House", "confidence": 0.7, "evidence": "box"}]}`

func photo(t *testing.T) string {
	t.Helper()
	return testimg.MakePhoto(t, filepath.Join(t.TempDir(), "photo.jpg"), nil, testimg.Options{Height: 400, Width: 300})
}

// transport is httpx.MockTransport: it sees the request as it would leave.
type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func respond(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}
}

// fakeInfomaniak is the chat completions endpoint: it answers in turn from a list. A string is the model's text, a
// *http.Response is sent as it is, an error fails the connection.
type fakeInfomaniak struct {
	t         *testing.T
	responses []any
	requests  []*http.Request
	bodies    []map[string]any
}

func (f *fakeInfomaniak) client() *ai.Infomaniak {
	client := ai.NewInfomaniak("secret-token", "4711", "google/gemma-4-31B-it")
	client.HTTP.Transport = transport(func(r *http.Request) (*http.Response, error) {
		f.requests = append(f.requests, r)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Error(err)
		}
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			f.t.Error(err)
		}
		f.bodies = append(f.bodies, body)
		answer := f.responses[0]
		f.responses = f.responses[1:]
		switch a := answer.(type) {
		case error:
			return nil, a
		case *http.Response:
			return a, nil
		}
		content, err := json.Marshal(answer)
		if err != nil {
			f.t.Error(err)
		}
		return respond(200, `{"choices": [{"message": {"content": `+string(content)+`}, "finish_reason": "stop"}]}`), nil
	})
	return client
}

func fake(t *testing.T, responses ...any) *fakeInfomaniak {
	return &fakeInfomaniak{t: t, responses: responses}
}

func ask(client ai.Client, content ...ai.Block) (string, error) {
	if content == nil {
		content = []ai.Block{{Text: "q"}}
	}
	answer, err := client.AskJSON(context.Background(), "s", content, json.RawMessage(recognize.SetSchema))
	return string(answer), err
}

func messages(body map[string]any) []any { return body["messages"].([]any) }

func message(body map[string]any, fromEnd int) map[string]any {
	all := messages(body)
	return all[len(all)-fromEnd].(map[string]any)
}

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatalf("%q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("%q: %v", want, err)
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Errorf("got %s, want %s", x, y)
	}
}

func TestInfomaniakRequestShape(t *testing.T) {
	f := fake(t, answerJSON)
	picture, err := ai.Image(t.Context(), photo(t))
	if err != nil {
		t.Fatal(err)
	}
	content := []ai.Block{{Text: "Parts list: …", Cache: true}, picture, {Text: "Which set?"}}
	got, err := f.client().AskJSON(t.Context(), "You identify sets.", content, json.RawMessage(recognize.SetSchema))
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, string(got), answerJSON)

	if len(f.requests) != 1 {
		t.Fatal(len(f.requests))
	}
	request := f.requests[0]
	if url := request.URL.String(); url != "https://api.infomaniak.com/2/ai/4711/openai/v1/chat/completions" {
		t.Error(url)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer secret-token" {
		t.Error(got)
	}
	body := f.bodies[0]
	if body["model"] != "google/gemma-4-31B-it" || body["temperature"] != 0.0 || body["max_tokens"] != 4000.0 {
		t.Error(body["model"], body["temperature"], body["max_tokens"])
	}
	format := body["response_format"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Error(format)
	}
	schema, _ := json.Marshal(format["json_schema"].(map[string]any)["schema"])
	sameJSON(t, string(schema), recognize.SetSchema)
	system, user := messages(body)[0].(map[string]any), messages(body)[1].(map[string]any)
	text := system["content"].(string)
	if system["role"] != "system" || !strings.HasPrefix(text, "You identify sets.") {
		t.Error(system)
	}
	// the schema is described in the prompt too, written as Python's json.dumps does
	want := "You identify sets.\n\nAnswer with only one JSON object, no text before or after it, matching this JSON" +
		" schema:\n" + recognize.SetSchema
	if text != want {
		t.Error(text)
	}
	parts := user["content"].([]any)
	first, _ := json.Marshal(parts[0])
	sameJSON(t, string(first), `{"type": "text", "text": "Parts list: …"}`) // no cache_control
	second := parts[1].(map[string]any)
	if second["type"] != "image_url" ||
		!strings.HasPrefix(second["image_url"].(map[string]any)["url"].(string), "data:image/jpeg;base64,") {
		t.Error(second["type"])
	}
	last, _ := json.Marshal(parts[2])
	sameJSON(t, string(last), `{"type": "text", "text": "Which set?"}`)
}

func TestInfomaniakAnswerInACodeFence(t *testing.T) {
	f := fake(t, "Here you go:\n```json\n"+answerJSON+"\n```")
	got, err := ask(f.client())
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, got, answerJSON)
}

func TestInfomaniakInvalidJsonIsRetriedOnce(t *testing.T) {
	f := fake(t, "I think it is the house set.", answerJSON)
	got, err := ask(f.client())
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, got, answerJSON)
	retry := message(f.bodies[1], 2)
	if retry["role"] != "assistant" || retry["content"] != "I think it is the house set." || len(retry) != 2 {
		t.Error(retry)
	}
	if hint := message(f.bodies[1], 1)["content"].(string); hint !=
		"The answer was not valid JSON. Answer again with only the JSON object." {
		t.Error(hint)
	}
}

func TestInfomaniakSchemaMismatchIsRetriedOnce(t *testing.T) {
	wrong := `{"candidates": [{"set_num": 1234, "name": "House", "confidence": "high", "evidence": ""}]}`
	f := fake(t, wrong, answerJSON)
	got, err := ask(f.client())
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, got, answerJSON)
	hint := message(f.bodies[1], 1)["content"].(string)
	if hint != "The answer did not match the schema: $.candidates[0].set_num is not a string;"+
		" $.candidates[0].confidence is not a number. Answer again with only the JSON object." {
		t.Error(hint)
	}
}

func TestInfomaniakSecondWrongAnswerRaises(t *testing.T) {
	f := fake(t, "nope", "still nope")
	_, err := ask(f.client())
	var aiErr *ai.Error
	if !errors.As(err, &aiErr) || aiErr.Message != "Infomaniak AI gave no usable answer: The answer was not valid JSON." {
		t.Error(err)
	}
	if len(f.requests) != 2 {
		t.Error(len(f.requests))
	}
}

func TestInfomaniakWithoutStructuredOutputFallsBackToThePrompt(t *testing.T) {
	rejected := respond(400, `{"error": "response_format not supported"}`)
	f := fake(t, rejected, answerJSON, answerJSON)
	client := f.client()
	got, err := ask(client)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, got, answerJSON)
	if _, ok := f.bodies[0]["response_format"]; !ok {
		t.Error("first request without response_format")
	}
	if _, ok := f.bodies[1]["response_format"]; ok {
		t.Error("second request with response_format")
	}
	if _, err := ask(client); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.bodies[2]["response_format"]; ok { // remembered
		t.Error("third request with response_format")
	}
}

type timeout struct{}

func (timeout) Error() string   { return "slow" }
func (timeout) Timeout() bool   { return true }
func (timeout) Temporary() bool { return true }

func TestInfomaniakErrors(t *testing.T) {
	for _, c := range []struct {
		response any
		message  string
	}{
		{respond(401, ""), "rejected INFOMANIAK_AI_TOKEN"},
		{respond(403, ""), "rejected INFOMANIAK_AI_TOKEN"},
		{respond(404, ""), "INFOMANIAK_AI_PRODUCT_ID"},
		{respond(429, ""), "rate limited"},
		{respond(502, ""), "HTTP 502"},
		{respond(200, `{"unexpected": true}`), "unexpected answer"},
		{respond(200, `{"choices": [{"message": {"content": "{"}, "finish_reason": "length"}]}`), "cut off"},
		{errors.New("no route"), "Cannot reach"},
		{timeout{}, "in time"},
	} {
		_, err := ask(fake(t, c.response).client())
		var aiErr *ai.Error
		if !errors.As(err, &aiErr) || !strings.Contains(aiErr.Message, c.message) {
			t.Error(c.message, err)
			continue
		}
		if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "4711") {
			t.Error(err)
		}
	}
}

// A real server that never answers: the whole request has a time limit.
func TestInfomaniakTimeLimit(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	client := ai.NewInfomaniak("secret-token", "4711", "m")
	client.BaseURL, client.Timeout = server.URL, 50*time.Millisecond
	if _, err := ask(client); err == nil || err.Error() != "Infomaniak AI did not answer in time" {
		t.Error(err)
	}
}

func TestSetAndPartFallbackThroughInfomaniak(t *testing.T) {
	path := photo(t)
	sets := &recognize.AISets{AI: fake(t, answerJSON).client()}
	got, err := sets.Identify(t.Context(), []string{path})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SetNum != "1234-1" || got[0].Score != 0.7 || got[0].Source != "infomaniak" ||
		got[0].Evidence == nil || *got[0].Evidence != "box" {
		t.Errorf("%+v", got)
	}

	parts := &recognize.AIParts{AI: fake(t,
		`{"candidates": [{"part_num": "3003", "confidence": 0.6, "reason": "2x2"}]}`).client()}
	candidates, err := parts.Recognize(t.Context(), path, map[string]string{"3003": "Brick 2 x 2"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(candidates)
	sameJSON(t, string(encoded), `[{"part_num": "3003", "name": "Brick 2 x 2", "score": 0.6, "img_url": null,`+
		` "source": "infomaniak", "reason": "2x2", "aliases": null}]`)

	_, err = (&recognize.AIParts{AI: fake(t, respond(429, "")).client()}).Recognize(t.Context(), path, map[string]string{})
	var recognitionErr *recognize.Error
	if !errors.As(err, &recognitionErr) || !strings.Contains(recognitionErr.Message, "rate limited") {
		t.Error(err)
	}
}

func TestSchemaErrors(t *testing.T) {
	for _, c := range []struct {
		value, schema string
		want          []string
	}{
		{answerJSON, recognize.SetSchema, nil},
		{`{}`, recognize.SetSchema, []string{"$.candidates is missing"}},
		{`{"candidates": [{"set_num": "1", "x": 1}]}`, recognize.SetSchema, []string{
			"$.candidates[0].name is missing",
			"$.candidates[0].confidence is missing",
			"$.candidates[0].evidence is missing",
			"$.candidates[0].x is not allowed",
		}},
		{`{"candidates": "none"}`, recognize.SetSchema, []string{"$.candidates is not an array"}},
		{`true`, `{"type": "number"}`, []string{"$ is not a number"}},
	} {
		got, err := ai.SchemaErrors(json.RawMessage(c.value), json.RawMessage(c.schema))
		if err != nil || !slices.Equal(got, c.want) {
			t.Error(c.value, got, err)
		}
	}
}

var infomaniak = config.Config{InfomaniakToken: "t", InfomaniakProductID: "1"}

func TestProviderChoice(t *testing.T) {
	with := func(c config.Config, change func(*config.Config)) config.Config { change(&c); return c }
	for _, c := range []struct {
		config   config.Config
		provider string
	}{
		{config.Config{}, "none"},
		{infomaniak, "infomaniak"},
		{config.Config{AnthropicKey: "k"}, "claude"}, // existing setups keep using Claude
		{with(infomaniak, func(c *config.Config) { c.AnthropicKey = "k" }), "infomaniak"},
		{config.Config{InfomaniakToken: "t", AnthropicKey: "k"}, "claude"}, // no product ID
		{with(infomaniak, func(c *config.Config) { c.AnthropicKey, c.AIProvider = "k", "claude" }), "claude"},
		{with(infomaniak, func(c *config.Config) { c.AIProvider = "None" }), "none"},
		{config.Config{AnthropicKey: "k", AIProvider: ""}, "claude"}, // AI_PROVIDER= in .env
	} {
		if got, err := ai.Provider(c.config); err != nil || got != c.provider {
			t.Error(c.config, got, err)
		}
	}
}

func TestUnknownProviderIsAnError(t *testing.T) {
	c := config.Config{AIProvider: "openai"}
	want := "AI_PROVIDER must be one of infomaniak, claude, none, not 'openai'"
	if _, err := ai.Provider(c); err == nil || err.Error() != want {
		t.Error(err)
	}
	if client, err := ai.New(c, slog.Default()); err == nil || client != nil {
		t.Error(client, err)
	}
}

// records collects a logger's messages.
type records struct{ messages *[]string }

func (records) Enabled(context.Context, slog.Level) bool { return true }
func (r records) Handle(_ context.Context, record slog.Record) error {
	*r.messages = append(*r.messages, record.Message)
	return nil
}
func (r records) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r records) WithGroup(string) slog.Handler      { return r }

func TestAiClientAndStartupLog(t *testing.T) {
	var logged []string
	log := slog.New(records{&logged})
	build := func(c config.Config) ai.Client {
		if c.AIModel == "" {
			c.AIModel = "google/gemma-4-31B-it"
		}
		client, err := ai.New(c, log)
		if err != nil {
			t.Fatal(err)
		}
		return client
	}

	client := build(infomaniak)
	if _, ok := client.(*ai.Infomaniak); !ok || client.Model() != "google/gemma-4-31B-it" || client.Name() != "infomaniak" {
		t.Error(client)
	}
	claude := build(config.Config{AnthropicKey: "k", ClaudeModel: "claude-x"})
	if _, ok := claude.(*ai.Claude); !ok || claude.Model() != "claude-x" || claude.Name() != "claude" {
		t.Error(claude)
	}
	none := infomaniak
	none.AIProvider = "none"
	if c := build(none); c != nil {
		t.Error(c)
	}
	if c := build(config.Config{AIProvider: "infomaniak"}); c != nil { // no credentials: off, no error
		t.Error(c)
	}
	if c := build(config.Config{AIProvider: "claude"}); c != nil {
		t.Error(c)
	}
	want := []string{
		"AI: infomaniak (google/gemma-4-31B-it)",
		"AI: claude (claude-x)",
		"AI: off",
		"AI: infomaniak needs INFOMANIAK_AI_TOKEN and INFOMANIAK_AI_PRODUCT_ID",
		"AI: off",
		"AI: claude needs ANTHROPIC_API_KEY",
		"AI: off",
	}
	if !slices.Equal(logged, want) {
		t.Errorf("%q", logged)
	}
}

func TestImageNeedsAPicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.WriteFile(path, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.Image(t.Context(), path); err == nil || err.Error() != "Cannot read image a.jpg" {
		t.Error(err)
	}
}
