package openai

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

const DefaultModel = "gpt-5.4"
const DefaultBaseURL = "https://api.openai.com/v1"

const (
	envAPIKey    = "OPENAI_API_KEY"
	envBaseURL   = "OPENAI_BASE_URL"
	envModel     = "OPENAI_MODEL"
	envOrgID     = "OPENAI_ORG_ID"
	envProjectID = "OPENAI_PROJECT_ID"
)

type Config struct {
	APIKey    string `json:"-"`
	BaseURL   string `json:"base_url,omitempty"`
	Model     string `json:"model"`
	OrgID     string `json:"org_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

type RuntimeSettings struct {
	APIKey    string
	BaseURL   string
	Model     string
	OrgID     string
	ProjectID string
}

type Adapter struct {
	cfg Config
}

func New(cfg Config) (*Adapter, error) {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}

	return &Adapter{cfg: normalized}, nil
}

func NewFromEnv(settings RuntimeSettings) (*Adapter, error) {
	cfg, err := ConfigFromEnv(settings, nil)
	if err != nil {
		return nil, err
	}

	return New(cfg)
}

func ConfigFromEnv(settings RuntimeSettings, lookup func(string) string) (Config, error) {
	if lookup == nil {
		lookup = os.Getenv
	}

	cfg := Config{
		APIKey:    firstNonEmpty(settings.APIKey, lookup(envAPIKey)),
		BaseURL:   firstNonEmpty(settings.BaseURL, lookup(envBaseURL)),
		Model:     firstNonEmpty(settings.Model, lookup(envModel)),
		OrgID:     firstNonEmpty(settings.OrgID, lookup(envOrgID)),
		ProjectID: firstNonEmpty(settings.ProjectID, lookup(envProjectID)),
	}

	return normalizeConfig(cfg)
}

func (a *Adapter) Config() Config {
	return a.cfg
}

func normalizeConfig(cfg Config) (Config, error) {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.OrgID = strings.TrimSpace(cfg.OrgID)
	cfg.ProjectID = strings.TrimSpace(cfg.ProjectID)

	if cfg.APIKey == "" {
		return Config{}, fmt.Errorf("missing required setting %s", envAPIKey)
	}

	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}

	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}

	if err := validateBaseURL(cfg.BaseURL); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func firstNonEmpty(candidates ...string) string {
	for _, candidate := range candidates {
		trimmed := strings.TrimSpace(candidate)
		if trimmed != "" {
			return trimmed
		}
	}

	return ""
}

func validateBaseURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid %s: must be an absolute http(s) URL", envBaseURL)
	}

	if !parsed.IsAbs() || parsed.Host == "" {
		return fmt.Errorf("invalid %s: must be an absolute http(s) URL", envBaseURL)
	}

	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("invalid %s: must be an absolute http(s) URL", envBaseURL)
	}

	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("invalid %s: must not include query or fragment", envBaseURL)
	}

	return nil
}
