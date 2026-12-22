// Package ai is the AI fallback for sets and parts: one small interface, two providers (ai.py, claude.py and
// infomaniak.py).
//
// A provider takes a system prompt, content and a JSON schema, and returns the answer as JSON, or fails with an *Error
// that has a short message. Only the photos leave the house, downscaled and encoded again as JPEG (which drops EXIF,
// e.g. GPS). Tokens, keys and the Infomaniak product ID are never part of an error.
package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/frankandreas/brick-tidy/backend-go/internal/config"
	"github.com/frankandreas/brick-tidy/backend-go/internal/vision"
)

// maxAnswer is far more than any answer; Python has no limit.
const maxAnswer = 16 << 20

// Block is one piece of content: a text, or a photo if JPEG is set.
type Block struct {
	Text  string
	Cache bool // a long prefix that repeats (only Claude uses it)
	JPEG  []byte
}

// Image is a photo as a block, downscaled so phone photos stay small.
func Image(ctx context.Context, path string) (Block, error) {
	jpeg, err := vision.AIJPEG(ctx, path)
	return Block{JPEG: jpeg}, err
}

// Error is a provider that could not give an answer. Any other error of AskJSON is one Python did not plan for.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Client asks one provider.
type Client interface {
	Name() string // "claude" or "infomaniak", also the candidates' source
	Model() string
	AskJSON(ctx context.Context, system string, content []Block, schema json.RawMessage) (json.RawMessage, error)
}

// Provider is AI_PROVIDER if set; else Infomaniak if configured, else Claude if configured, else "none".
func Provider(c config.Config) (string, error) {
	switch provider := strings.ToLower(strings.TrimSpace(c.AIProvider)); {
	case provider == "infomaniak" || provider == "claude" || provider == "none":
		return provider, nil
	case provider != "":
		return "", fmt.Errorf("AI_PROVIDER must be one of infomaniak, claude, none, not '%s'", provider)
	case c.InfomaniakToken != "" && c.InfomaniakProductID != "":
		return "infomaniak", nil
	case c.AnthropicKey != "":
		return "claude", nil
	}
	return "none", nil
}

// New is the AI for the set and part fallback, or nil (the fallback is off); it logs the choice.
func New(c config.Config, log *slog.Logger) (Client, error) {
	provider, err := Provider(c)
	if err != nil {
		return nil, err
	}
	var client Client
	switch provider {
	case "infomaniak":
		if c.InfomaniakToken != "" && c.InfomaniakProductID != "" {
			client = NewInfomaniak(c.InfomaniakToken, c.InfomaniakProductID, c.AIModel)
		} else {
			log.Warn("AI: infomaniak needs INFOMANIAK_AI_TOKEN and INFOMANIAK_AI_PRODUCT_ID")
		}
	case "claude":
		if c.AnthropicKey != "" {
			client = NewClaude(c.AnthropicKey, c.ClaudeModel, c.AnthropicBaseURL)
		} else {
			log.Warn("AI: claude needs ANTHROPIC_API_KEY")
		}
	}
	if client == nil {
		log.Info("AI: off")
		return nil, nil
	}
	log.Info(fmt.Sprintf("AI: %s (%s)", client.Name(), client.Model()))
	return client, nil
}

// httpClient follows no redirect: a key or token goes to the configured service only.
func httpClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
