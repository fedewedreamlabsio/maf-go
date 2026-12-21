package tools

import (
	"context"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestKVTool(t *testing.T) {
	t.Run("set then get returns last value for key", func(t *testing.T) {
		registry := NewRegistry()
		if err := registry.Register(NewKVTool()); err != nil {
			t.Fatalf("register kv: %v", err)
		}

		executor, err := NewExecutor("run-kv", registry, []string{"kv"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		setOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-set",
			Tool: "kv",
			Input: map[string]any{
				"operation": "set",
				"key":       "greeting",
				"value":     "hello",
			},
		})
		if err != nil {
			t.Fatalf("execute kv set: %v", err)
		}
		if !setOutcome.Succeeded() {
			t.Fatalf("expected successful set, got failure: %+v", setOutcome.Failure)
		}

		getOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-get",
			Tool: "kv",
			Input: map[string]any{
				"operation": "get",
				"key":       "greeting",
			},
		})
		if err != nil {
			t.Fatalf("execute kv get: %v", err)
		}
		if !getOutcome.Succeeded() {
			t.Fatalf("expected successful get, got failure: %+v", getOutcome.Failure)
		}

		if found, _ := getOutcome.Output["found"].(bool); !found {
			t.Fatalf("expected found=true, got output %#v", getOutcome.Output)
		}
		if value, _ := getOutcome.Output["value"].(string); value != "hello" {
			t.Fatalf("unexpected value: %#v", getOutcome.Output["value"])
		}

		setAgainOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-set-again",
			Tool: "kv",
			Input: map[string]any{
				"operation": "set",
				"key":       "greeting",
				"value":     "updated",
			},
		})
		if err != nil {
			t.Fatalf("execute kv set again: %v", err)
		}
		if !setAgainOutcome.Succeeded() {
			t.Fatalf("expected successful second set, got failure: %+v", setAgainOutcome.Failure)
		}

		getAgainOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-get-again",
			Tool: "kv",
			Input: map[string]any{
				"operation": "get",
				"key":       "greeting",
			},
		})
		if err != nil {
			t.Fatalf("execute kv get again: %v", err)
		}
		if value, _ := getAgainOutcome.Output["value"].(string); value != "updated" {
			t.Fatalf("expected latest value, got %#v", getAgainOutcome.Output["value"])
		}
	})

	t.Run("missing keys are distinct from empty values", func(t *testing.T) {
		registry := NewRegistry()
		if err := registry.Register(NewKVTool()); err != nil {
			t.Fatalf("register kv: %v", err)
		}

		executor, err := NewExecutor("run-kv", registry, []string{"kv"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		missingOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-missing",
			Tool: "kv",
			Input: map[string]any{
				"operation": "get",
				"key":       "absent",
			},
		})
		if err != nil {
			t.Fatalf("execute kv missing get: %v", err)
		}
		if found, _ := missingOutcome.Output["found"].(bool); found {
			t.Fatalf("expected found=false for missing key, got output %#v", missingOutcome.Output)
		}
		if _, exists := missingOutcome.Output["value"]; exists {
			t.Fatalf("expected missing key response to omit value, got %#v", missingOutcome.Output)
		}

		_, err = executor.Execute(context.Background(), Call{
			ID:   "call-empty-set",
			Tool: "kv",
			Input: map[string]any{
				"operation": "set",
				"key":       "blank",
				"value":     "",
			},
		})
		if err != nil {
			t.Fatalf("execute kv empty set: %v", err)
		}

		emptyOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-empty-get",
			Tool: "kv",
			Input: map[string]any{
				"operation": "get",
				"key":       "blank",
			},
		})
		if err != nil {
			t.Fatalf("execute kv empty get: %v", err)
		}
		if found, _ := emptyOutcome.Output["found"].(bool); !found {
			t.Fatalf("expected found=true for empty value key, got output %#v", emptyOutcome.Output)
		}
		if value, _ := emptyOutcome.Output["value"].(string); value != "" {
			t.Fatalf("expected empty string value, got %#v", emptyOutcome.Output["value"])
		}
	})

	t.Run("invalid operation fails validation before tool_called", func(t *testing.T) {
		registry := NewRegistry()
		if err := registry.Register(NewKVTool()); err != nil {
			t.Fatalf("register kv: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-kv", registry, []string{"kv"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		_, err = executor.Execute(context.Background(), Call{
			ID:   "call-invalid-op",
			Tool: "kv",
			Input: map[string]any{
				"operation": "delete",
				"key":       "k",
			},
		})
		if err == nil {
			t.Fatal("expected validation error for invalid kv operation")
		}

		vErr, ok := err.(*ValidationError)
		if !ok {
			t.Fatalf("expected ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != ValidationInvalidArgs {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if got := appender.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}
		if got := appender.countByType(trace.EventError); got != 1 {
			t.Fatalf("expected one validation error event, got %d", got)
		}
	})
}
