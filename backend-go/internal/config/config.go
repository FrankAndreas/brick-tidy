// Package config reads the settings from environment variables: config.py's, under the same names. Unlike Python it
// reads no .env file itself (compose passes it on), and an empty variable means the default.
package config

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is what the environment says.
type Config struct {
	BrickognizeURL, BrickognizeSetsURL, RebrickableAPIKey string
	// The AI asked when Brickognize is unsure about a set or a part: "infomaniak", "claude" or "none". Empty:
	// Infomaniak if its token is set, else Claude if its key is set.
	AIProvider, InfomaniakToken, InfomaniakProductID, AIModel, AnthropicKey, ClaudeModel string
	// AnthropicBaseURL is ANTHROPIC_BASE_URL, which Python's Anthropic SDK reads itself. Empty: Anthropic's.
	AnthropicBaseURL     string
	ConfidenceThreshold  float64
	DataDir, FrontendDir string
}

// Load reads the variables through getenv (os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	get := func(name, fallback string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return fallback
	}
	c := Config{
		BrickognizeURL:      get("BRICKOGNIZE_URL", "https://api.brickognize.com/predict/"),
		BrickognizeSetsURL:  get("BRICKOGNIZE_SETS_URL", "https://api.brickognize.com/predict/sets/"),
		RebrickableAPIKey:   get("REBRICKABLE_API_KEY", ""),
		AIProvider:          get("AI_PROVIDER", ""),
		InfomaniakToken:     get("INFOMANIAK_AI_TOKEN", ""),
		InfomaniakProductID: get("INFOMANIAK_AI_PRODUCT_ID", ""),
		AIModel:             get("AI_MODEL", "google/gemma-4-31B-it"), // Infomaniak's model
		AnthropicKey:        get("ANTHROPIC_API_KEY", ""),
		AnthropicBaseURL:    get("ANTHROPIC_BASE_URL", ""),
		ClaudeModel:         get("CLAUDE_MODEL", "claude-opus-5-5"),
		DataDir:             filepath.Clean(get("DATA_DIR", "data")),
		FrontendDir:         filepath.Clean(get("FRONTEND_DIR", "frontend")),
	}
	threshold, err := strconv.ParseFloat(strings.TrimSpace(get("CONFIDENCE_THRESHOLD", "0.5")), 64)
	if err != nil {
		return Config{}, errors.New("CONFIDENCE_THRESHOLD is not a number")
	}
	c.ConfidenceThreshold = threshold
	return c, nil
}

// DBPath is the database's file.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "brick_tidy.sqlite3") }

// PhotosDir holds the uploaded photos.
func (c Config) PhotosDir() string { return filepath.Join(c.DataDir, "photos") }

// CropsDir holds the pictures of single bricks.
func (c Config) CropsDir() string { return filepath.Join(c.DataDir, "crops") }

// RebrickableDir holds the catalog's CSV files.
func (c Config) RebrickableDir() string { return filepath.Join(c.DataDir, "rebrickable") }
