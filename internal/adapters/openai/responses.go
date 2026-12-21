package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

type Message struct {
	Role    string
	Content string
}

type ToolDefinition struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type Request struct {
	PreviousResponseID string
	Messages           []Message
	Tools              []ToolDefinition
}

type TextBlock struct {
	Text string
}

type ToolCall struct {
	CallID    string
	Name      string
	Arguments map[string]any
}

type OutputItem struct {
	Type     string
	Text     string
	ToolCall *ToolCall
}

type Response struct {
	ResponseID    string
	AssistantText []TextBlock
	ToolCalls     []ToolCall
	Output        []OutputItem
	Usage         Usage
}

type Usage struct {
	InputTokens  int
	OutputTokens int
	TotalTokens  int
}

type ProviderErrorCode string

const (
	ProviderErrorAuth      ProviderErrorCode = "provider_auth_error"
	ProviderErrorRateLimit ProviderErrorCode = "provider_rate_limit"
	ProviderErrorServer    ProviderErrorCode = "provider_server_error"
	ProviderErrorRequest   ProviderErrorCode = "provider_request_error"
	ProviderErrorMalformed ProviderErrorCode = "provider_malformed_payload"
	ProviderErrorTimeout   ProviderErrorCode = "provider_timeout"
)

type ProviderError struct {
	Code       ProviderErrorCode
	StatusCode int
	Message    string
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}

	if e.StatusCode > 0 {
		return fmt.Sprintf("%s (status %d): %s", e.Code, e.StatusCode, strings.TrimSpace(e.Message))
	}

	return fmt.Sprintf("%s: %s", e.Code, strings.TrimSpace(e.Message))
}

func (a *Adapter) Complete(ctx context.Context, req Request) (Response, error) {
	if a == nil {
		return Response{}, fmt.Errorf("adapter is nil")
	}

	if ctx == nil {
		ctx = context.Background()
	}

	body, err := buildResponsesRequestBody(a.cfg.Model, req)
	if err != nil {
		return Response{}, err
	}

	endpoint := strings.TrimRight(a.cfg.BaseURL, "/") + "/responses"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("build provider request: %w", err)
	}

	httpReq.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	if a.cfg.OrgID != "" {
		httpReq.Header.Set("OpenAI-Organization", a.cfg.OrgID)
	}
	if a.cfg.ProjectID != "" {
		httpReq.Header.Set("OpenAI-Project", a.cfg.ProjectID)
	}

	httpClient := &http.Client{}
	httpResp, err := httpClient.Do(httpReq)
	if err != nil {
		return Response{}, classifyTransportFailure(err)
	}
	defer httpResp.Body.Close()

	raw, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return Response{}, &ProviderError{Code: ProviderErrorRequest, Message: "failed to read provider response body"}
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return Response{}, classifyStatusFailure(httpResp.StatusCode, raw)
	}

	result, err := normalizeProviderResponse(raw)
	if err != nil {
		return Response{}, &ProviderError{Code: ProviderErrorMalformed, Message: err.Error()}
	}

	// Map wire names back only to tools declared for this request.
	for i := range result.ToolCalls {
		for _, tool := range req.Tools {
			if result.ToolCalls[i].Name == strings.ReplaceAll(tool.Name, ".", "_") {
				result.ToolCalls[i].Name = tool.Name
				break
			}
		}
	}
	for i, n := 0, 0; i < len(result.Output); i++ {
		if result.Output[i].ToolCall != nil {
			result.Output[i].ToolCall.Name = result.ToolCalls[n].Name
			n++
		}
	}
	return result, nil
}

func buildResponsesRequestBody(model string, req Request) ([]byte, error) {
	providerReq := struct {
		PreviousResponseID string           `json:"previous_response_id,omitempty"`
		Model              string           `json:"model"`
		Input              []map[string]any `json:"input"`
		Tools              []map[string]any `json:"tools,omitempty"`
	}{
		PreviousResponseID: req.PreviousResponseID,
		Model:              strings.TrimSpace(model),
		Input:              make([]map[string]any, 0, len(req.Messages)),
		Tools:              make([]map[string]any, 0, len(req.Tools)),
	}

	for _, message := range req.Messages {
		role := strings.TrimSpace(message.Role)
		if role == "" {
			return nil, fmt.Errorf("message role is required")
		}

		if role == "tool" {
			var result struct {
				CallID string          `json:"call_id"`
				Output json.RawMessage `json:"output"`
			}
			if err := json.Unmarshal([]byte(message.Content), &result); err != nil || strings.TrimSpace(result.CallID) == "" || len(result.Output) == 0 {
				return nil, fmt.Errorf("tool result needs a call_id and output")
			}
			providerReq.Input = append(providerReq.Input, map[string]any{
				"type": "function_call_output", "call_id": result.CallID, "output": string(result.Output),
			})
			continue
		}
		providerReq.Input = append(providerReq.Input, map[string]any{
			"role": role,
			"content": []map[string]any{{
				"type": "input_text",
				"text": message.Content,
			}},
		})
	}

	for _, tool := range req.Tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			return nil, fmt.Errorf("tool name is required")
		}

		params := cloneStringAnyMap(tool.Parameters)
		if len(params) == 0 {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}

		providerReq.Tools = append(providerReq.Tools, map[string]any{
			"type":        "function",
			"name":        strings.ReplaceAll(name, ".", "_"),
			"strict":      false,
			"description": strings.TrimSpace(tool.Description),
			"parameters":  params,
		})
	}

	raw, err := json.Marshal(providerReq)
	if err != nil {
		return nil, fmt.Errorf("encode provider request body: %w", err)
	}

	return raw, nil
}

func normalizeProviderResponse(raw []byte) (Response, error) {
	type providerContent struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}

	type providerOutput struct {
		Type      string            `json:"type"`
		Content   []providerContent `json:"content,omitempty"`
		CallID    string            `json:"call_id,omitempty"`
		Name      string            `json:"name,omitempty"`
		Arguments json.RawMessage   `json:"arguments,omitempty"`
	}

	type providerResponse struct {
		ID     string           `json:"id"`
		Output []providerOutput `json:"output"`
		Usage  struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}

	var parsed providerResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode provider response: %w", err)
	}

	responseID := strings.TrimSpace(parsed.ID)
	if responseID == "" {
		return Response{}, fmt.Errorf("provider response id is required")
	}

	if len(parsed.Output) == 0 {
		return Response{}, fmt.Errorf("provider response output is required")
	}

	result := Response{
		ResponseID:    responseID,
		AssistantText: make([]TextBlock, 0),
		ToolCalls:     make([]ToolCall, 0),
		Output:        make([]OutputItem, 0),
		Usage: Usage{
			InputTokens:  parsed.Usage.InputTokens,
			OutputTokens: parsed.Usage.OutputTokens,
			TotalTokens:  parsed.Usage.TotalTokens,
		},
	}

	for _, output := range parsed.Output {
		switch output.Type {
		case "message":
			for _, content := range output.Content {
				if content.Type != "output_text" && content.Type != "text" {
					continue
				}

				text := TextBlock{Text: content.Text}
				result.AssistantText = append(result.AssistantText, text)
				result.Output = append(result.Output, OutputItem{Type: "text", Text: text.Text})
			}
		case "function_call":
			callID := strings.TrimSpace(output.CallID)
			name := strings.TrimSpace(output.Name)
			if callID == "" || name == "" {
				return Response{}, fmt.Errorf("malformed function_call output: call_id and name are required")
			}

			arguments, err := decodeArguments(output.Arguments)
			if err != nil {
				return Response{}, fmt.Errorf("malformed function_call output: %w", err)
			}

			call := ToolCall{CallID: callID, Name: name, Arguments: arguments}
			result.ToolCalls = append(result.ToolCalls, call)
			callCopy := call
			result.Output = append(result.Output, OutputItem{Type: "tool_call", ToolCall: &callCopy})
		}
	}

	if len(result.Output) == 0 {
		return Response{}, fmt.Errorf("provider response output did not include supported items")
	}

	return result, nil
}

func decodeArguments(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	}

	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return nil, fmt.Errorf("decode function_call arguments string: %w", err)
		}

		encoded = strings.TrimSpace(encoded)
		if encoded == "" {
			return map[string]any{}, nil
		}

		trimmed = []byte(encoded)
	}

	decoded := map[string]any{}
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return nil, fmt.Errorf("decode function_call arguments JSON: %w", err)
	}

	if decoded == nil {
		return map[string]any{}, nil
	}

	return decoded, nil
}

func classifyTransportFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &ProviderError{Code: ProviderErrorTimeout, Message: "provider request timed out"}
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &ProviderError{Code: ProviderErrorTimeout, Message: "provider request timed out"}
	}

	if errors.Is(err, context.Canceled) {
		return &ProviderError{Code: ProviderErrorTimeout, Message: "provider request canceled"}
	}

	return &ProviderError{Code: ProviderErrorRequest, Message: "provider request failed"}
}

func classifyStatusFailure(statusCode int, body []byte) error {
	message := extractProviderErrorMessage(body)
	if message == "" {
		message = http.StatusText(statusCode)
	}

	code := ProviderErrorRequest
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		code = ProviderErrorAuth
	case statusCode == http.StatusTooManyRequests:
		code = ProviderErrorRateLimit
	case statusCode >= 500:
		code = ProviderErrorServer
	}

	return &ProviderError{Code: code, StatusCode: statusCode, Message: message}
}

func extractProviderErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}

	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return trimmed
	}

	if errorObj, ok := parsed["error"].(map[string]any); ok {
		if message, ok := errorObj["message"].(string); ok {
			return strings.TrimSpace(message)
		}
	}

	if message, ok := parsed["message"].(string); ok {
		return strings.TrimSpace(message)
	}

	return trimmed
}

func cloneStringAnyMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}

	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = value
	}

	return cloned
}
