package ai_test

// What the Anthropic SDK does for Python and Claude does itself: the request's headers, its retries and its errors. The
// expected values are what the Python image (anthropic 2.20.0) sent and said to a fake server.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
)

type reply struct {
	status int
	body   string
	header []string
}

const ok = `{"type": "message", "content": [{"type": "thinking", "thinking": ""},` +
	` {"type": "text", "text": "{\"candidates\": []}"}], "stop_reason": "end_turn"}`

func apiError(status int, header ...string) reply {
	return reply{status, `{"type": "error", "error": {"type": "invalid_request_error", "message": "bad"},` +
		` "request_id": "req_1"}`, header}
}

// claudeServer answers in turn, the last reply for ever after.
type claudeServer struct {
	sync.Mutex
	replies []reply
	headers []http.Header
	bodies  []string
	paths   []string
}

func serve(t *testing.T, replies ...reply) (*claudeServer, *ai.Claude) {
	s := &claudeServer{replies: replies}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		defer s.Unlock()
		body, _ := io.ReadAll(r.Body)
		s.headers, s.bodies, s.paths = append(s.headers, r.Header), append(s.bodies, string(body)), append(s.paths, r.URL.String())
		next := s.replies[0]
		if len(s.replies) > 1 {
			s.replies = s.replies[1:]
		}
		for i := 0; i+1 < len(next.header); i += 2 {
			w.Header().Set(next.header[i], next.header[i+1])
		}
		w.WriteHeader(next.status)
		_, _ = io.WriteString(w, next.body)
	}))
	t.Cleanup(server.Close)
	client := ai.NewClaude("sk-test", "claude-opus-5-5", server.URL+"/")
	client.RetryWait = time.Millisecond
	return s, client
}

func TestClaudeRequest(t *testing.T) {
	s, client := serve(t, reply{status: 200, body: ok})
	got, err := client.AskJSON(t.Context(), "sys", []ai.Block{{Text: "hi", Cache: true}, {JPEG: []byte{0, 0, 0}},
		{Text: "q"}}, json.RawMessage(`{"type": "object"}`))
	if err != nil || string(got) != `{"candidates": []}` {
		t.Fatal(string(got), err)
	}
	header := s.headers[0]
	for name, want := range map[string]string{
		"Authorization":     "Bearer sk-test",
		"Anthropic-Version": "2026-10-21",
		"Anthropic-Beta":    "server-side-fallback-2026-07-01",
		"Content-Type":      "application/json",
		"X-Api-Key":         "",
	} {
		if header.Get(name) != want {
			t.Error(name, header.Get(name))
		}
	}
	if s.paths[0] != "/v1/messages" {
		t.Error(s.paths[0])
	}
	sameJSON(t, s.bodies[0], `{"model": "claude-opus-5-5", "max_tokens": 16000, "fallbacks": "default", "system": "sys",
		"output_config": {"effort": "medium", "format": {"type": "json_schema", "schema": {"type": "object"}}},
		"messages": [{"role": "user", "content": [
			{"type": "text", "text": "hi", "cache_control": {"type": "ephemeral"}},
			{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "AAAA"}},
			{"type": "text", "text": "q"}]}]}`)
}

func TestClaudeRetriesTwice(t *testing.T) {
	s, client := serve(t, apiError(529), apiError(529), reply{status: 200, body: ok})
	if got, err := ask(client); err != nil || got != `{"candidates": []}` {
		t.Error(got, err)
	}
	if len(s.bodies) != 3 || s.bodies[0] != s.bodies[2] {
		t.Error(len(s.bodies))
	}
	s, client = serve(t, apiError(401))
	if _, err := ask(client); err == nil || err.Error() != "Claude rejected ANTHROPIC_API_KEY" || len(s.bodies) != 1 {
		t.Error(err, len(s.bodies))
	}
}

func TestClaudeErrors(t *testing.T) {
	const items = " (request_id: req_1, path: /v1/messages, type: invalid_request_error)"
	for _, c := range []struct {
		reply    reply
		requests int
		message  string
	}{
		{apiError(400), 1, "Claude request failed: 400 bad" + items},
		{apiError(403), 1, "Claude request failed: 403 bad" + items},
		{apiError(404), 1, "Claude request failed: 404 bad" + items},
		{apiError(413), 1, "Claude request failed: 413 bad" + items},
		{apiError(408), 3, "Claude request failed: 408 bad" + items},
		{apiError(409), 3, "Claude request failed: 409 bad" + items},
		{apiError(429), 3, "Claude is rate limited; try again later"},
		{apiError(500), 3, "Claude request failed: 500 bad" + items},
		{apiError(529), 3, "Claude request failed: 529 bad" + items},
		{apiError(500, "x-should-retry", "false"), 1, "Claude request failed: 500 bad" + items},
		{apiError(400, "x-should-retry", "true"), 3, "Claude request failed: 400 bad" + items},
		{reply{status: 500, body: "  oops\n"}, 3, "Claude request failed: 500 oops (path: /v1/messages)"},
		{reply{status: 502}, 3, "Claude request failed: 502 status code (no body) (path: /v1/messages)"},
		{reply{status: 400, body: `{"a": [1, "<b>"]}`, header: []string{"request-id", "req_h"}}, 1,
			`Claude request failed: 400 {"a":[1,"<b>"]} (request_id: req_h, path: /v1/messages)`},
		{reply{status: 400, body: `{"error": {"message": "m", "details": {"error_code": "c"}}}`}, 1,
			"Claude request failed: 400 m (error_code: c, path: /v1/messages)"},
		{reply{status: 400, body: `{"error": {"message": "m", "details": {"limit": 2}}}`}, 1,
			"Claude request failed: 400 m (path: /v1/messages)\n\n{\n  \"limit\": 2\n}"},
		// Python's SDK follows redirects; this one doesn't (spec: no redirects).
		{reply{status: 307, body: "moved", header: []string{"Location", "/elsewhere"}}, 1,
			"Claude request failed: moved (path: /v1/messages)"},
		{reply{status: 200, body: `{"stop_reason": "refusal", "content": []}`}, 1, "Claude declined to answer for these photos"},
		{reply{status: 200, body: `{"stop_reason": "max_tokens", "content": []}`}, 1, "Claude's answer was cut off"},
	} {
		s, client := serve(t, c.reply)
		_, err := ask(client)
		var aiErr *ai.Error
		if !errors.As(err, &aiErr) || aiErr.Message != c.message || len(s.bodies) != c.requests {
			t.Errorf("%d %q: %d requests, %q", c.reply.status, c.reply.body, len(s.bodies), err)
		}
	}
}

// What Python answers with a 500, not with a message in the detection: no AiError.
func TestClaudeAnswersThatAreNoAnswer(t *testing.T) {
	for _, body := range []string{"<html>", `{"stop_reason": "end_turn", "content": []}`,
		`{"stop_reason": "schema_enforcement_failed", "content": [{"type": "text", "text": "{\"cand"}]}`} {
		_, client := serve(t, reply{status: 200, body: body})
		_, err := ask(client)
		var aiErr *ai.Error
		if err == nil || errors.As(err, &aiErr) {
			t.Error(body, err)
		}
	}
}

func TestClaudeWaitsAsTheServerSays(t *testing.T) {
	for _, header := range [][]string{{"retry-after-ms", "100"}, {"retry-after", "0.1"}} {
		s, client := serve(t, apiError(429, header...), reply{status: 200, body: ok})
		start := time.Now()
		if _, err := ask(client); err != nil || len(s.bodies) != 2 {
			t.Fatal(err, len(s.bodies))
		}
		if waited := time.Since(start); waited < 100*time.Millisecond {
			t.Error(header, waited)
		}
	}
}

func TestClaudeBackOff(t *testing.T) {
	client := ai.NewClaude("k", "m", "")
	if client.RetryWait != 500*time.Millisecond || client.Timeout != 10*time.Minute || client.BaseURL != "https://api.anthropic.com" {
		t.Error(client.RetryWait, client.Timeout, client.BaseURL)
	}
	var waits []time.Duration
	for retries := range 7 {
		waits = append(waits, client.Backoff(retries, nil))
	}
	for i, most := range []time.Duration{500, 1000, 2000, 4000, 8000, 8000, 8000} {
		most *= time.Millisecond
		if waits[i] > most || waits[i] < most*3/4 {
			t.Error(i, waits[i])
		}
	}
	for value, want := range map[string]time.Duration{"2": 2 * time.Second, "70": 70 * time.Second, "0": 0, "-1": 0, "x": 0} {
		got := client.Backoff(0, http.Header{"Retry-After": {value}})
		if want == 0 && (got > 500*time.Millisecond || got < 375*time.Millisecond) || want != 0 && got != want {
			t.Error(value, got)
		}
	}
	date := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if got := client.Backoff(0, http.Header{"Retry-After": {date}}); got < 28*time.Second || got > 30*time.Second {
		t.Error(got)
	}
}

func TestClaudeCannotBeReached(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client := ai.NewClaude("sk-test", "m", server.URL)
	client.RetryWait = time.Millisecond
	_, err := ask(client)
	if err == nil || err.Error() != "Cannot reach the Claude API" {
		t.Error(err)
	}

	// a server that never answers: every attempt has a time limit, and it is retried
	release := make(chan struct{})
	var requests []string
	var lock sync.Mutex
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		lock.Lock()
		requests = append(requests, r.URL.Path)
		lock.Unlock()
		<-release
	}))
	defer slow.Close()
	defer close(release)
	client = ai.NewClaude("sk-test", "m", slow.URL)
	client.RetryWait, client.Timeout = time.Millisecond, 100*time.Millisecond
	_, err = ask(client)
	lock.Lock()
	defer lock.Unlock()
	if err == nil || err.Error() != "Cannot reach the Claude API" || !slices.Equal(requests,
		[]string{"/v1/messages", "/v1/messages", "/v1/messages"}) || strings.Contains(err.Error(), "sk-test") {
		t.Error(err, requests)
	}
}
