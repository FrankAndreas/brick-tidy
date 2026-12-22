package ai

// Infomaniak's AI (OpenAI-compatible chat API, processed in Switzerland): infomaniak.py.
//
// The schema is asked for with response_format json_schema. If the service rejects that, it is left out from then on.
// Either way the schema is also described in the prompt, the answer is checked against it, and a wrong answer gets one
// retry.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/standstill"
)

const (
	infomaniakBase    = "https://api.infomaniak.com"
	infomaniakTimeout = 90 * time.Second // without progress
	maxTokens         = 4000
)

// Infomaniak is the provider "infomaniak".
type Infomaniak struct {
	BaseURL string
	HTTP    *http.Client
	Timeout time.Duration // without progress

	token, productID, model string
	noSchema                atomic.Bool // the service has rejected response_format
}

// NewInfomaniak asks Infomaniak's AI.
func NewInfomaniak(token, productID, model string) *Infomaniak {
	return &Infomaniak{BaseURL: infomaniakBase, HTTP: httpClient(nil), Timeout: infomaniakTimeout,
		token: token, productID: productID, model: model}
}

// Name is "infomaniak".
func (c *Infomaniak) Name() string { return "infomaniak" }

// Model is the model asked.
func (c *Infomaniak) Model() string { return c.model }

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // a string or []any
}

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	Temperature    int             `json:"temperature"`
	MaxTokens      int             `json:"max_tokens"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
}

type responseFormat struct {
	Type       string `json:"type"`
	JSONSchema struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
		Strict bool            `json:"strict"`
	} `json:"json_schema"`
}

// AskJSON asks, and asks once more if the answer doesn't fit the schema.
func (c *Infomaniak) AskJSON(ctx context.Context, system string, content []Block, schema json.RawMessage) (json.RawMessage, error) {
	parts := make([]any, len(content))
	for i, b := range content {
		if b.JPEG != nil {
			url := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b.JPEG)
			parts[i] = map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}}
		} else {
			parts[i] = map[string]string{"type": "text", "text": b.Text} // no prompt caching here
		}
	}
	// The schema is written as Python's json.dumps does, which is how the callers' schemas are written
	prompt := "Answer with only one JSON object, no text before or after it, matching this JSON schema:\n" + string(schema)
	messages := []chatMessage{{"system", system + "\n\n" + prompt}, {"user", parts}}

	answer, err := c.complete(ctx, messages, schema)
	if err != nil {
		return nil, err
	}
	value, err := parse(answer, schema)
	var wrong *Error
	if !errors.As(err, &wrong) {
		return value, err
	}
	// One retry, telling the model what was wrong.
	messages = append(messages, chatMessage{"assistant", answer},
		chatMessage{"user", wrong.Message + " Answer again with only the JSON object."})
	if answer, err = c.complete(ctx, messages, schema); err != nil {
		return nil, err
	}
	value, err = parse(answer, schema)
	if errors.As(err, &wrong) {
		return nil, &Error{"Infomaniak AI gave no usable answer: " + wrong.Message}
	}
	return value, err
}

// post sends one request and reads the whole answer. Its errors name neither the URL (the product ID) nor the token.
func (c *Infomaniak) post(ctx context.Context, request chatRequest) (int, []byte, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return 0, nil, err
	}
	ctx, watch, stop := standstill.Start(ctx, c.Timeout)
	defer stop()
	unreachable := &Error{"Cannot reach the Infomaniak AI"}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.BaseURL+"/2/ai/"+c.productID+"/openai/v1/chat/completions", watch.Reader(bytes.NewReader(body)))
	if err != nil {
		return 0, nil, unreachable
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if body, err = io.ReadAll(io.LimitReader(watch.Reader(resp.Body), maxAnswer)); err == nil {
			return resp.StatusCode, body, nil
		}
	}
	var timeout interface{ Timeout() bool }
	if errors.As(watch.Err(err), &timeout) && timeout.Timeout() {
		return 0, nil, &Error{"Infomaniak AI did not answer in time"}
	}
	return 0, nil, unreachable
}

// complete gives the model's text.
func (c *Infomaniak) complete(ctx context.Context, messages []chatMessage, schema json.RawMessage) (string, error) {
	request := chatRequest{Model: c.model, Messages: messages, MaxTokens: maxTokens}
	if !c.noSchema.Load() {
		format := &responseFormat{Type: "json_schema"}
		format.JSONSchema.Name, format.JSONSchema.Schema, format.JSONSchema.Strict = "answer", schema, true
		request.ResponseFormat = format
	}
	status, body, err := c.post(ctx, request)
	if err == nil && (status == 400 || status == 422) && request.ResponseFormat != nil {
		// Model or service without structured output: rely on prompt and check.
		c.noSchema.Store(true)
		request.ResponseFormat = nil
		status, body, err = c.post(ctx, request)
	}
	switch {
	case err != nil:
		return "", err
	case status == 401 || status == 403:
		return "", &Error{"Infomaniak rejected INFOMANIAK_AI_TOKEN (needs the ai-tools scope)"}
	case status == 404:
		return "", &Error{"Infomaniak AI not found: check INFOMANIAK_AI_PRODUCT_ID and AI_MODEL"}
	case status == 429:
		return "", &Error{"Infomaniak AI is rate limited; try again later"}
	case status >= 400 && status < 600:
		return "", &Error{"Infomaniak AI request failed (HTTP " + strconv.Itoa(status) + ")"}
	}
	return chatText(body)
}

// chatText is the first choice's text.
func chatText(body []byte) (string, error) {
	unexpected := &Error{"Infomaniak AI sent an unexpected answer"}
	var response map[string]json.RawMessage
	var choices []map[string]json.RawMessage
	var message map[string]json.RawMessage
	if json.Unmarshal(body, &response) != nil || json.Unmarshal(response["choices"], &choices) != nil ||
		len(choices) == 0 || json.Unmarshal(choices[0]["message"], &message) != nil {
		return "", unexpected
	}
	content, ok := message["content"]
	if !ok {
		return "", unexpected
	}
	var finish string
	if json.Unmarshal(choices[0]["finish_reason"], &finish) == nil && finish == "length" {
		return "", &Error{"Infomaniak AI's answer was cut off"}
	}
	var text string // stays empty for null
	if json.Unmarshal(content, &text) != nil {
		text = string(content)
	}
	return text, nil
}

var fence = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)```")

// parse is the JSON object in the answer (also inside a ``` fence), checked against the schema.
func parse(answer string, schema json.RawMessage) (json.RawMessage, error) {
	text := strings.TrimSpace(answer)
	if fenced := fence.FindStringSubmatch(text); fenced != nil {
		text = strings.TrimSpace(fenced[1])
	}
	if start, end := strings.Index(text, "{"), strings.LastIndex(text, "}"); start >= 0 && start < end {
		text = text[start : end+1]
	}
	value := json.RawMessage(text)
	if !json.Valid(value) {
		return nil, &Error{"The answer was not valid JSON."}
	}
	errs, err := SchemaErrors(value, schema)
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, &Error{"The answer did not match the schema: " + strings.Join(errs[:min(5, len(errs))], "; ") + "."}
	}
	return value, nil
}
