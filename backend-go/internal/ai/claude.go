package ai

// Claude over plain HTTP: claude.py's request (structured JSON output, safety fallback, cached parts list), with what
// the Anthropic SDK 2.20.0 does around it: its headers, its two retries and the text of its errors.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	claudeBase    = "https://api.anthropic.com"
	claudePath    = "/v1/messages"
	claudeVersion = "2026-10-21"
	// On a safety decline, the API retries on Anthropic's recommended fallback model.
	claudeBeta    = "server-side-fallback-2026-07-01"
	claudeTimeout = 10 * time.Minute // of one attempt
	claudeRetries = 2
	// The SDK waits 0.5 s before the first retry, twice that before the next, 8 s at most.
	claudeRetryWait = 500 * time.Millisecond
)

// Claude is the provider "claude".
type Claude struct {
	BaseURL   string
	HTTP      *http.Client
	Timeout   time.Duration // of one attempt
	RetryWait time.Duration // before the first retry

	key, model string
}

// NewClaude asks Claude; an empty baseURL is Anthropic's.
func NewClaude(key, model, baseURL string) *Claude {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if baseURL == "" {
		baseURL = claudeBase
	}
	return &Claude{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: httpClient(transport), Timeout: claudeTimeout,
		RetryWait: claudeRetryWait, key: key, model: model}
}

// Name is "claude".
func (c *Claude) Name() string { return "claude" }

// Model is the model asked.
func (c *Claude) Model() string { return c.model }

type claudeRequest struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	Fallbacks string `json:"fallbacks"`
	System    string `json:"system"`
	Output    struct {
		Effort string `json:"effort"`
		Format struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema"`
		} `json:"format"`
	} `json:"output_config"`
	Messages []claudeMessage `json:"messages"`
}

type claudeMessage struct {
	Role    string        `json:"role"`
	Content []claudeBlock `json:"content"`
}

type claudeBlock struct {
	Type         string        `json:"type"`
	Text         *string       `json:"text,omitempty"`
	Source       *claudeSource `json:"source,omitempty"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type claudeSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"` // base64 in JSON
}

type cacheControl struct {
	Type string `json:"type"`
}

// AskJSON is one request with structured JSON output.
func (c *Claude) AskJSON(ctx context.Context, system string, content []Block, schema json.RawMessage) (json.RawMessage, error) {
	request := claudeRequest{Model: c.model, MaxTokens: 16000, Fallbacks: "default", System: system}
	request.Output.Effort, request.Output.Format.Type, request.Output.Format.Schema = "medium", "json_schema", schema
	blocks := make([]claudeBlock, len(content))
	for i, b := range content {
		if b.JPEG != nil {
			blocks[i] = claudeBlock{Type: "image", Source: &claudeSource{"base64", "image/jpeg", b.JPEG}}
			continue
		}
		blocks[i] = claudeBlock{Type: "text", Text: &b.Text}
		if b.Cache {
			blocks[i].CacheControl = &cacheControl{"ephemeral"}
		}
	}
	request.Messages = []claudeMessage{{"user", blocks}}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	answer, err := c.send(ctx, body)
	if err != nil {
		return nil, err
	}

	var response struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(answer, &response); err != nil {
		return nil, fmt.Errorf("Claude's answer: %w", err)
	}
	switch response.StopReason {
	case "refusal":
		return nil, &Error{"Claude declined to answer for these photos"}
	case "max_tokens":
		return nil, &Error{"Claude's answer was cut off"}
	}
	for _, block := range response.Content {
		if block.Type == "text" {
			if !json.Valid([]byte(block.Text)) {
				break
			}
			return json.RawMessage(block.Text), nil
		}
	}
	return nil, fmt.Errorf("Claude's answer holds no JSON (stop reason %q)", response.StopReason)
}

// attempt sends the request once. An error means the API was not reached or its answer broke off.
func (c *Claude) attempt(ctx context.Context, body []byte) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+claudePath, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	for name, value := range map[string]string{"Authorization": "Bearer " + c.key, "Anthropic-Version": claudeVersion,
		"Anthropic-Beta": claudeBeta, "Content-Type": "application/json", "Accept": "application/json"} {
		req.Header.Set(name, value)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp.StatusCode, resp.Header, answer, err
}

// send is the request with the SDK's retries. It gives the body of a 200.
func (c *Claude) send(ctx context.Context, body []byte) ([]byte, error) {
	for retries := 0; ; retries++ {
		status, header, answer, err := c.attempt(ctx, body)
		if err == nil && status >= 200 && status < 300 {
			return answer, nil
		}
		if retries < claudeRetries && (err != nil || retryable(status, header)) {
			select {
			case <-time.After(c.Backoff(retries, header)):
				continue
			case <-ctx.Done():
			}
		}
		switch {
		case err != nil:
			return nil, &Error{"Cannot reach the Claude API"}
		case status == 401:
			return nil, &Error{"Claude rejected ANTHROPIC_API_KEY"}
		case status == 429:
			return nil, &Error{"Claude is rate limited; try again later"}
		}
		return nil, &Error{"Claude request failed: " + statusMessage(status, header, answer)}
	}
}

// retryable is the SDK's choice of the statuses worth another try.
func retryable(status int, header http.Header) bool {
	switch header.Get("x-should-retry") {
	case "true":
		return true
	case "false":
		return false
	}
	return status == 408 || status == 409 || status == 429 || status >= 500
}

// Backoff is how long to wait before the next try after that many retries: what the server asks for, or else twice as
// long each time, up to a quarter less by chance.
func (c *Claude) Backoff(retries int, header http.Header) time.Duration {
	if after, ok := retryAfter(header); ok && after > 0 {
		return after
	}
	wait := min(c.RetryWait<<retries, 16*c.RetryWait)
	return time.Duration(float64(wait) * (1 - 0.25*rand.Float64()))
}

func retryAfter(header http.Header) (time.Duration, bool) {
	duration := func(value string, unit time.Duration) (time.Duration, bool) {
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || math.IsNaN(n) {
			return 0, false
		}
		return time.Duration(max(-1, min(n, 4_294_967)) * float64(unit)), true
	}
	if after, ok := duration(header.Get("retry-after-ms"), time.Millisecond); ok {
		return after, true
	}
	value := header.Get("retry-after")
	if after, ok := duration(value, time.Second); ok {
		return after, true
	}
	if date, err := http.ParseTime(value); err == nil {
		return time.Until(date), true
	}
	return 0, false
}

// statusMessage is the SDK's message of an error status: the status, the API's message (or the body), then what
// identifies the failure.
func statusMessage(status int, header http.Header, body []byte) string {
	var response struct {
		Error     json.RawMessage `json:"error"`
		RequestID any             `json:"request_id"`
	}
	raw := bytes.TrimSpace(body)
	isJSON := json.Valid(raw)
	var apiError struct {
		Message any             `json:"message"`
		Type    any             `json:"type"`
		Details json.RawMessage `json:"details"`
	}
	var details map[string]any
	text := string(raw)
	if isJSON {
		// what isn't an object leaves the fields empty
		_ = json.Unmarshal(raw, &response)
		_ = json.Unmarshal(response.Error, &apiError)
		_ = json.Unmarshal(apiError.Details, &details)
		var asString string
		var compact bytes.Buffer
		if json.Unmarshal(raw, &asString) == nil && asString != "" {
			text = asString
		} else if json.Compact(&compact, raw) == nil {
			text = compact.String()
		}
	}
	message, _ := apiError.Message.(string)
	hasText := message != "" || (!isJSON && text != "")
	if message != "" {
		text = message
	}
	switch {
	case len(raw) == 0:
		text = fmt.Sprintf("%d status code (no body)", status)
	case status >= 400:
		text = fmt.Sprintf("%d %s", status, text)
	}

	var items []string
	add := func(label string, values ...any) {
		for _, value := range values {
			if s, _ := value.(string); s != "" {
				items = append(items, label+": "+s)
				return
			}
		}
	}
	add("error_code", details["error_code"])
	add("request_id", header.Get("request-id"), response.RequestID)
	add("path", claudePath)
	add("type", apiError.Type)
	text += " (" + strings.Join(items, ", ") + ")"

	keys := slices.Collect(func(yield func(string) bool) {
		for key := range details {
			if key != "error_code" && !yield(key) {
				return
			}
		}
	})
	var indented bytes.Buffer
	if hasText && len(apiError.Details) > 0 && string(apiError.Details) != "null" &&
		(len(keys) > 0 || details == nil) && json.Indent(&indented, apiError.Details, "", "  ") == nil {
		text += "\n\n" + indented.String()
	}
	return text
}
