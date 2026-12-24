package config

import (
	"path/filepath"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestEmptyVariablesMeanTheDefault(t *testing.T) {
	unset, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		BrickognizeURL:      "https://api.brickognize.com/predict/",
		BrickognizeSetsURL:  "https://api.brickognize.com/predict/sets/",
		AIModel:             "google/gemma-4-31B-it",
		ClaudeModel:         "claude-opus-5-5",
		ConfidenceThreshold: 0.5,
		DataDir:             "data",
		FrontendDir:         "frontend",
	}
	if unset != want {
		t.Errorf("defaults: %+v", unset)
	}
	// compose passes an empty line of .env on as an empty variable
	empty, err := Load(func(string) string { return "" })
	if err != nil || empty != want {
		t.Errorf("empty variables: %+v, %v", empty, err)
	}
}

func TestLoadReadsEveryVariable(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"BRICKOGNIZE_URL": "a", "BRICKOGNIZE_SETS_URL": "b", "REBRICKABLE_API_KEY": "c", "AI_PROVIDER": "d",
		"INFOMANIAK_AI_TOKEN": "e", "INFOMANIAK_AI_PRODUCT_ID": "f", "AI_MODEL": "g", "ANTHROPIC_API_KEY": "h",
		"CLAUDE_MODEL": "i", "CONFIDENCE_THRESHOLD": " 0.75 ", "DATA_DIR": "/data/", "FRONTEND_DIR": "/app/frontend",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		BrickognizeURL: "a", BrickognizeSetsURL: "b", RebrickableAPIKey: "c", AIProvider: "d", InfomaniakToken: "e",
		InfomaniakProductID: "f", AIModel: "g", AnthropicKey: "h", ClaudeModel: "i", ConfidenceThreshold: 0.75,
		DataDir: "/data", FrontendDir: "/app/frontend",
	}
	if cfg != want {
		t.Errorf("%+v", cfg)
	}
	for got, want := range map[string]string{
		cfg.DBPath():         filepath.Join("/data", "brick_tidy.sqlite3"),
		cfg.PhotosDir():      "/data/photos",
		cfg.CropsDir():       "/data/crops",
		cfg.RebrickableDir(): "/data/rebrickable",
	} {
		if got != want {
			t.Errorf("path %q, want %q", got, want)
		}
	}
}

func TestAThresholdThatIsNoNumberIsRefused(t *testing.T) {
	if _, err := Load(env(map[string]string{"CONFIDENCE_THRESHOLD": "half"})); err == nil {
		t.Error("no error")
	}
}
