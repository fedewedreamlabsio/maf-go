package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

type httpFetchInput struct {
	URL       string            `json:"url"`
	Method    string            `json:"method,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

type allowlistRule struct {
	scheme     string
	host       string
	pathPrefix string
}

func NewHTTPFetchTool(allowlist []string) Tool {
	rules := make([]allowlistRule, 0, len(allowlist))
	for _, raw := range allowlist {
		rule, ok := parseAllowlistRule(raw)
		if !ok {
			continue
		}
		rules = append(rules, rule)
	}

	return NewTypedTool("http.fetch", invokeHTTPFetch(rules), func(input httpFetchInput) error {
		return validateHTTPFetchInput(input, rules)
	})
}

func validateHTTPFetchInput(input httpFetchInput, rules []allowlistRule) error {
	if strings.TrimSpace(input.URL) == "" {
		return fmt.Errorf("url is required")
	}

	if input.TimeoutMS < 0 {
		return fmt.Errorf("timeout_ms must be >= 0")
	}

	parsed, err := url.Parse(strings.TrimSpace(input.URL))
	if err != nil || parsed == nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("url must be an absolute http(s) URL")
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("url scheme must be http or https")
	}

	if !isAllowlisted(parsed, rules) {
		return fmt.Errorf("url %q is not in the tool allowlist", input.URL)
	}

	return nil
}

func invokeHTTPFetch(rules []allowlistRule) TypedInvoker[httpFetchInput] {
	return func(ctx context.Context, input httpFetchInput) (map[string]any, error) {
		if ctx == nil {
			ctx = context.Background()
		}

		runCtx := ctx
		cancel := func() {}
		if input.TimeoutMS > 0 {
			runCtx, cancel = context.WithTimeout(ctx, time.Duration(input.TimeoutMS)*time.Millisecond)
		}
		defer cancel()

		method := strings.TrimSpace(input.Method)
		if method == "" {
			method = http.MethodGet
		}

		req, err := http.NewRequestWithContext(runCtx, method, strings.TrimSpace(input.URL), strings.NewReader(input.Body))
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}
		for k, v := range input.Headers {
			req.Header.Set(k, v)
		}

		client := &http.Client{
			CheckRedirect: func(next *http.Request, _ []*http.Request) error {
				if next == nil || next.URL == nil {
					return fmt.Errorf("redirect target URL is invalid")
				}

				if !isAllowlisted(next.URL, rules) {
					return fmt.Errorf("redirect target %q is not in the tool allowlist", next.URL.String())
				}

				return nil
			},
		}

		resp, err := client.Do(req)
		if err != nil {
			return nil, classifyTransportError(runCtx, err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, NewClassifiedError("transport_error", fmt.Errorf("read response body: %w", err))
		}

		return map[string]any{
			"status_code": resp.StatusCode,
			"body":        string(body),
		}, nil
	}
}

func classifyTransportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return NewClassifiedError("transport_error", fmt.Errorf("transport timeout: %w", err))
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return NewClassifiedError("transport_error", fmt.Errorf("transport timeout: %w", err))
	}

	return NewClassifiedError("transport_error", fmt.Errorf("transport failure: %w", err))
}

func parseAllowlistRule(raw string) (allowlistRule, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return allowlistRule{}, false
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || parsed == nil {
		return allowlistRule{}, false
	}

	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return allowlistRule{}, false
	}

	return allowlistRule{
		scheme:     scheme,
		host:       strings.ToLower(parsed.Host),
		pathPrefix: cleanPathPrefix(parsed.Path),
	}, true
}

func cleanPathPrefix(rawPath string) string {
	if strings.TrimSpace(rawPath) == "" {
		return "/"
	}

	cleaned := path.Clean(rawPath)
	if cleaned == "." {
		return "/"
	}
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned
}

func isAllowlisted(parsedURL *url.URL, rules []allowlistRule) bool {
	if parsedURL == nil || len(rules) == 0 {
		return false
	}

	targetScheme := strings.ToLower(parsedURL.Scheme)
	targetHost := strings.ToLower(parsedURL.Host)
	targetPath := cleanPathPrefix(parsedURL.Path)

	for _, rule := range rules {
		if rule.scheme != targetScheme || rule.host != targetHost {
			continue
		}

		if rule.pathPrefix == "/" || targetPath == rule.pathPrefix || strings.HasPrefix(targetPath, rule.pathPrefix+"/") {
			return true
		}
	}

	return false
}
