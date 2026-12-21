package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/adapters/openai"
	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
)

func TestResponsesToolContinuation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Previous string           `json:"previous_response_id"`
			Input    []map[string]any `json:"input"`
			Tools    []map[string]any `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad request", 400)
			return
		}
		if len(body.Tools) != 1 || body.Tools[0]["name"] != "fs_read" || body.Tools[0]["strict"] != false {
			t.Errorf("wrong tool declaration: %#v", body.Tools)
		}
		w.Header().Set("Content-Type", "application/json")
		if body.Previous == "" {
			if len(body.Input) != 1 || body.Input[0]["role"] != "user" {
				t.Errorf("unexpected first request: %#v", body)
			}
			json.NewEncoder(w).Encode(providerToolCallResponse("resp_1", "call_1", "fs_read", map[string]any{"path": "note.txt"}))
			return
		}
		if body.Previous != "resp_1" || len(body.Input) != 1 || body.Input[0]["type"] != "function_call_output" ||
			body.Input[0]["call_id"] != "call_1" || body.Input[0]["output"] != `{"text":"hello"}` {
			t.Errorf("unexpected continuation: %#v", body)
		}
		json.NewEncoder(w).Encode(providerFinalResponse("resp_2", "hello"))
	}))
	defer server.Close()
	client, err := openai.New(openai.Config{APIKey: "example", BaseURL: server.URL, Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	a := &openAIRuntimeAdapter{adapter: client, toolDefinitions: toolDefinitionsForAllowlist([]string{"fs.read"})}
	req := runtime.ModelRequest{Messages: []runtime.Message{{Role: "user", Content: "read note.txt"}}}
	first, err := a.Complete(context.Background(), req)
	if err != nil || len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "fs.read" {
		t.Fatalf("first response: %#v, %v", first, err)
	}
	req.Messages = append(req.Messages, runtime.Message{Role: "assistant", Content: "Reading the note."}, runtime.Message{Role: "tool", Content: `{"call_id":"call_1","output":{"text":"hello"}}`})
	final, err := a.Complete(context.Background(), req)
	if err != nil || len(final.AssistantText) != 1 || final.AssistantText[0] != "hello" {
		t.Fatalf("continuation: %#v, %v", final, err)
	}
}
