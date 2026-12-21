package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestResponsesMapping(t *testing.T) {
	type capturedRequest struct {
		Authorization string
		Body          map[string]any
	}

	captured := &capturedRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("expected path /v1/responses, got %s", r.URL.Path)
		}

		captured.Authorization = r.Header.Get("Authorization")

		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&captured.Body); err != nil {
			t.Fatalf("decode request body: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_1",
			"output": [
				{
					"type": "message",
					"role": "assistant",
					"content": [
						{"type": "output_text", "text": "First"},
						{"type": "output_text", "text": "Second"}
					]
				},
				{
					"type": "function_call",
					"call_id": "call_1",
					"name": "kv",
					"arguments": "{\"operation\":\"get\",\"key\":\"theme\"}"
				}
			]
		}`))
	}))
	defer server.Close()

	cfg, err := ConfigFromEnv(RuntimeSettings{BaseURL: server.URL + "/v1"}, mapLookup(map[string]string{
		"OPENAI_API_KEY": "sk-test",
		"OPENAI_MODEL":   "gpt-env",
	}))
	if err != nil {
		t.Fatalf("ConfigFromEnv returned error: %v", err)
	}

	adapter, err := New(cfg)
	if err != nil {
		t.Fatalf("New returned error: %v", err)
	}

	res, err := adapter.Complete(context.Background(), Request{
		Messages: []Message{
			{Role: "system", Content: "follow instructions"},
			{Role: "user", Content: "read the value"},
		},
		Tools: []ToolDefinition{
			{
				Name:        "kv",
				Description: "get/set key values",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"operation": map[string]any{"type": "string"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Complete returned error: %v", err)
	}

	if captured.Authorization != "Bearer sk-test" {
		t.Fatalf("expected auth header, got %q", captured.Authorization)
	}

	if got := captured.Body["model"]; got != "gpt-env" {
		t.Fatalf("expected model gpt-env, got %#v", got)
	}

	inputItems := captured.Body["input"].([]any)
	if len(inputItems) != 2 {
		t.Fatalf("expected 2 input messages, got %d", len(inputItems))
	}

	first := inputItems[0].(map[string]any)
	second := inputItems[1].(map[string]any)
	if first["role"] != "system" || second["role"] != "user" {
		t.Fatalf("message order not preserved: %#v", inputItems)
	}

	firstText := first["content"].([]any)[0].(map[string]any)["text"]
	secondText := second["content"].([]any)[0].(map[string]any)["text"]
	if firstText != "follow instructions" || secondText != "read the value" {
		t.Fatalf("message content not preserved: %#v", inputItems)
	}

	tools := captured.Body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected one tool declaration, got %d", len(tools))
	}
	if got := tools[0].(map[string]any)["name"]; got != "kv" {
		t.Fatalf("expected kv tool declaration, got %#v", got)
	}

	if len(res.AssistantText) != 2 || res.AssistantText[0].Text != "First" || res.AssistantText[1].Text != "Second" {
		t.Fatalf("assistant text blocks not preserved: %#v", res.AssistantText)
	}

	if len(res.ToolCalls) != 1 {
		t.Fatalf("expected one tool call, got %d", len(res.ToolCalls))
	}

	call := res.ToolCalls[0]
	if call.CallID != "call_1" || call.Name != "kv" {
		t.Fatalf("tool call metadata not preserved: %#v", call)
	}
	if call.Arguments["operation"] != "get" || call.Arguments["key"] != "theme" {
		t.Fatalf("tool call arguments not preserved: %#v", call.Arguments)
	}

	if len(res.Output) != 3 {
		t.Fatalf("expected 3 output items preserving order, got %d", len(res.Output))
	}
	if res.Output[0].Type != "text" || res.Output[1].Type != "text" || res.Output[2].Type != "tool_call" {
		t.Fatalf("unexpected output order: %#v", res.Output)
	}
}

func TestResponsesMultiTool(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_multi",
			"output": [
				{
					"type": "message",
					"role": "assistant",
					"content": [
						{"type": "output_text", "text": "Need two tools"}
					]
				},
				{
					"type": "function_call",
					"call_id": "call_a",
					"name": "fs.read",
					"arguments": "{\"path\":\"/tmp/a.txt\"}"
				},
				{
					"type": "function_call",
					"call_id": "call_b",
					"name": "kv",
					"arguments": "{\"operation\":\"set\",\"key\":\"theme\",\"value\":\"dark\"}"
				}
			]
		}`))
	}))
	defer server.Close()

	adapter, err := New(Config{APIKey: "sk-test", BaseURL: server.URL, Model: "gpt-5.4"})
	if err != nil {
		t.Fatalf("New returned error: %v", err)
	}

	res, err := adapter.Complete(context.Background(), Request{
		Messages: []Message{{Role: "user", Content: "do work"}},
		Tools: []ToolDefinition{
			{Name: "fs.read", Parameters: map[string]any{"type": "object"}},
			{Name: "kv", Parameters: map[string]any{"type": "object"}},
		},
	})
	if err != nil {
		t.Fatalf("Complete returned error: %v", err)
	}

	if len(res.ToolCalls) != 2 {
		t.Fatalf("expected two tool calls, got %d", len(res.ToolCalls))
	}

	if res.ToolCalls[0].CallID != "call_a" || res.ToolCalls[0].Name != "fs.read" {
		t.Fatalf("first tool call not preserved: %#v", res.ToolCalls[0])
	}
	if res.ToolCalls[0].Arguments["path"] != "/tmp/a.txt" {
		t.Fatalf("first tool call args not preserved: %#v", res.ToolCalls[0].Arguments)
	}

	if res.ToolCalls[1].CallID != "call_b" || res.ToolCalls[1].Name != "kv" {
		t.Fatalf("second tool call not preserved: %#v", res.ToolCalls[1])
	}
	if res.ToolCalls[1].Arguments["operation"] != "set" || res.ToolCalls[1].Arguments["key"] != "theme" {
		t.Fatalf("second tool call args not preserved: %#v", res.ToolCalls[1].Arguments)
	}

	if len(res.AssistantText) != 1 || res.AssistantText[0].Text != "Need two tools" {
		t.Fatalf("assistant text not preserved: %#v", res.AssistantText)
	}
}

func TestProviderFailures(t *testing.T) {
	req := Request{Messages: []Message{{Role: "user", Content: "hello"}}}

	tests := []struct {
		name         string
		status       int
		body         string
		expectedCode ProviderErrorCode
	}{
		{
			name:         "auth failure",
			status:       http.StatusUnauthorized,
			body:         `{"error":{"message":"bad api key"}}`,
			expectedCode: ProviderErrorAuth,
		},
		{
			name:         "rate limit",
			status:       http.StatusTooManyRequests,
			body:         `{"error":{"message":"slow down"}}`,
			expectedCode: ProviderErrorRateLimit,
		},
		{
			name:         "provider 5xx",
			status:       http.StatusBadGateway,
			body:         `{"error":{"message":"gateway failed"}}`,
			expectedCode: ProviderErrorServer,
		},
		{
			name:         "malformed payload",
			status:       http.StatusOK,
			body:         `{"id":"resp_1","output":[{"type":"function_call","call_id":"call_1","name":"kv","arguments":"not-json"}]}`,
			expectedCode: ProviderErrorMalformed,
		},
		{
			name:         "malformed payload missing id and output",
			status:       http.StatusOK,
			body:         `{}`,
			expectedCode: ProviderErrorMalformed,
		},
		{
			name:         "malformed payload with incomplete message output",
			status:       http.StatusOK,
			body:         `{"id":"resp_1","output":[{"type":"message"}]}`,
			expectedCode: ProviderErrorMalformed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			adapter, err := New(Config{APIKey: "sk-test", BaseURL: server.URL, Model: "gpt-5.4"})
			if err != nil {
				t.Fatalf("New returned error: %v", err)
			}

			_, err = adapter.Complete(context.Background(), req)
			if err == nil {
				t.Fatalf("expected provider error")
			}

			var providerErr *ProviderError
			if !errors.As(err, &providerErr) {
				t.Fatalf("expected ProviderError, got %T (%v)", err, err)
			}

			if providerErr.Code != tc.expectedCode {
				t.Fatalf("expected provider error code %q, got %q", tc.expectedCode, providerErr.Code)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(250 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"resp_1","output":[]}`))
		}))
		defer server.Close()

		adapter, err := New(Config{APIKey: "sk-test", BaseURL: server.URL, Model: "gpt-5.4"})
		if err != nil {
			t.Fatalf("New returned error: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		_, err = adapter.Complete(ctx, req)
		if err == nil {
			t.Fatalf("expected timeout error")
		}

		var providerErr *ProviderError
		if !errors.As(err, &providerErr) {
			t.Fatalf("expected ProviderError, got %T (%v)", err, err)
		}

		if providerErr.Code != ProviderErrorTimeout {
			t.Fatalf("expected timeout code %q, got %q", ProviderErrorTimeout, providerErr.Code)
		}
	})
}
