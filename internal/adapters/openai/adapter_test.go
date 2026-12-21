package openai

import (
	"strings"
	"testing"
)

func TestAdapterConfig(t *testing.T) {
	t.Run("loads from env when runtime settings are empty", func(t *testing.T) {
		cfg, err := ConfigFromEnv(RuntimeSettings{}, mapLookup(map[string]string{
			"OPENAI_API_KEY":    "sk-env",
			"OPENAI_BASE_URL":   "https://example.test/v1",
			"OPENAI_MODEL":      "gpt-env",
			"OPENAI_ORG_ID":     "org-env",
			"OPENAI_PROJECT_ID": "proj-env",
		}))
		if err != nil {
			t.Fatalf("ConfigFromEnv returned error: %v", err)
		}

		if cfg.APIKey != "sk-env" {
			t.Fatalf("expected env api key, got %q", cfg.APIKey)
		}
		if cfg.BaseURL != "https://example.test/v1" {
			t.Fatalf("expected env base url, got %q", cfg.BaseURL)
		}
		if cfg.Model != "gpt-env" {
			t.Fatalf("expected env model, got %q", cfg.Model)
		}
		if cfg.OrgID != "org-env" {
			t.Fatalf("expected env org id, got %q", cfg.OrgID)
		}
		if cfg.ProjectID != "proj-env" {
			t.Fatalf("expected env project id, got %q", cfg.ProjectID)
		}
	})

	t.Run("runtime settings override env", func(t *testing.T) {
		cfg, err := ConfigFromEnv(RuntimeSettings{
			APIKey:  "sk-runtime",
			BaseURL: "https://runtime.test/v1",
			Model:   "gpt-runtime",
		}, mapLookup(map[string]string{
			"OPENAI_API_KEY":  "sk-env",
			"OPENAI_BASE_URL": "https://env.test/v1",
			"OPENAI_MODEL":    "gpt-env",
		}))
		if err != nil {
			t.Fatalf("ConfigFromEnv returned error: %v", err)
		}

		if cfg.APIKey != "sk-runtime" {
			t.Fatalf("expected runtime api key override, got %q", cfg.APIKey)
		}
		if cfg.BaseURL != "https://runtime.test/v1" {
			t.Fatalf("expected runtime base url override, got %q", cfg.BaseURL)
		}
		if cfg.Model != "gpt-runtime" {
			t.Fatalf("expected runtime model override, got %q", cfg.Model)
		}
	})
}

func TestAdapterMissingCredentials(t *testing.T) {
	t.Run("missing OPENAI_API_KEY fails fast", func(t *testing.T) {
		_, err := ConfigFromEnv(RuntimeSettings{}, mapLookup(map[string]string{}))
		if err == nil {
			t.Fatalf("expected missing credential error")
		}

		if !strings.Contains(err.Error(), "OPENAI_API_KEY") {
			t.Fatalf("expected missing setting in error, got %q", err.Error())
		}
	})

	t.Run("invalid config error does not leak secrets", func(t *testing.T) {
		secret := "sk-secret-value"
		_, err := ConfigFromEnv(RuntimeSettings{
			APIKey:  secret,
			BaseURL: "not-a-url",
		}, nil)
		if err == nil {
			t.Fatalf("expected invalid base url error")
		}

		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked api key: %q", err.Error())
		}
	})

	t.Run("base URL query or fragment fails preflight validation", func(t *testing.T) {
		tests := []struct {
			name    string
			baseURL string
		}{
			{name: "query", baseURL: "https://example.test/v1?foo=bar"},
			{name: "fragment", baseURL: "https://example.test/v1#frag"},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ConfigFromEnv(RuntimeSettings{
					APIKey:  "sk-test",
					BaseURL: tc.baseURL,
				}, nil)
				if err == nil {
					t.Fatalf("expected invalid base url error")
				}

				if !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
					t.Fatalf("expected OPENAI_BASE_URL error context, got %q", err.Error())
				}
			})
		}
	})
}

func TestDefaultModelSelection(t *testing.T) {
	t.Run("defaults to gpt-5.4 when model is not supplied", func(t *testing.T) {
		a, err := New(Config{APIKey: "sk-test"})
		if err != nil {
			t.Fatalf("New returned error: %v", err)
		}

		if got := a.Config().Model; got != DefaultModel {
			t.Fatalf("expected default model %q, got %q", DefaultModel, got)
		}
	})

	t.Run("runtime model override wins over env model", func(t *testing.T) {
		cfg, err := ConfigFromEnv(RuntimeSettings{Model: "gpt-run"}, mapLookup(map[string]string{
			"OPENAI_API_KEY": "sk-env",
			"OPENAI_MODEL":   "gpt-env",
		}))
		if err != nil {
			t.Fatalf("ConfigFromEnv returned error: %v", err)
		}

		if cfg.Model != "gpt-run" {
			t.Fatalf("expected runtime model override, got %q", cfg.Model)
		}
	})
}

func mapLookup(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}
