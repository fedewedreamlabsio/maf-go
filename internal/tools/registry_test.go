package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

type recordingAppender struct {
	events []trace.Event
}

func (a *recordingAppender) Append(event trace.Event) error {
	a.events = append(a.events, event)
	return nil
}

func (a *recordingAppender) countByType(typ string) int {
	count := 0
	for _, event := range a.events {
		if event.Type == typ {
			count++
		}
	}
	return count
}

type echoInput struct {
	Text string `json:"text"`
}

func TestToolRegistry(t *testing.T) {
	r := NewRegistry()
	echo := NewTypedTool("echo", func(_ context.Context, input echoInput) (map[string]any, error) {
		return map[string]any{"text": input.Text}, nil
	}, func(input echoInput) error {
		if strings.TrimSpace(input.Text) == "" {
			return fmt.Errorf("text is required")
		}
		return nil
	})

	if err := r.Register(echo); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}

	if err := r.Register(echo); err == nil {
		t.Fatal("expected duplicate registration error")
	}

	tool, ok := r.Lookup("echo")
	if !ok {
		t.Fatal("expected lookup hit")
	}

	if tool.Name() != "echo" {
		t.Fatalf("unexpected tool name: %s", tool.Name())
	}

	names := r.Names()
	if len(names) != 1 || names[0] != "echo" {
		t.Fatalf("unexpected registered names: %#v", names)
	}
}

func TestToolValidation(t *testing.T) {
	r := NewRegistry()

	invoked := 0
	echo := NewTypedTool("echo", func(_ context.Context, input echoInput) (map[string]any, error) {
		invoked++
		return map[string]any{"text": input.Text}, nil
	}, func(input echoInput) error {
		if strings.TrimSpace(input.Text) == "" {
			return fmt.Errorf("text is required")
		}
		return nil
	})

	hidden := NewTypedTool("hidden", func(_ context.Context, _ struct{}) (map[string]any, error) {
		invoked++
		return map[string]any{"ok": true}, nil
	}, nil)

	if err := r.Register(echo); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}
	if err := r.Register(hidden); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}

	appender := &recordingAppender{}
	executor, err := NewExecutor("run-1", r, []string{"echo"}, appender)
	if err != nil {
		t.Fatalf("NewExecutor returned error: %v", err)
	}

	tests := []struct {
		name     string
		call     Call
		wantCode ValidationCode
	}{
		{
			name:     "unknown tool",
			call:     Call{ID: "call-unknown", Tool: "missing", Input: map[string]any{"text": "hi"}},
			wantCode: ValidationUnknownTool,
		},
		{
			name:     "disallowed tool",
			call:     Call{ID: "call-disallowed", Tool: "hidden", Input: map[string]any{}},
			wantCode: ValidationToolNotAllowed,
		},
		{
			name:     "missing required field",
			call:     Call{ID: "call-missing", Tool: "echo", Input: map[string]any{}},
			wantCode: ValidationInvalidArgs,
		},
		{
			name:     "wrong value type",
			call:     Call{ID: "call-type", Tool: "echo", Input: map[string]any{"text": 42}},
			wantCode: ValidationInvalidArgs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := executor.Execute(context.Background(), tt.call)
			if err == nil {
				t.Fatal("expected validation error")
			}

			var vErr *ValidationError
			if !errors.As(err, &vErr) {
				t.Fatalf("expected ValidationError, got %T (%v)", err, err)
			}

			if vErr.Code != tt.wantCode {
				t.Fatalf("unexpected validation code: got %s want %s", vErr.Code, tt.wantCode)
			}
		})
	}

	if invoked != 0 {
		t.Fatalf("expected zero tool invocations, got %d", invoked)
	}

	if got := appender.countByType(trace.EventToolCalled); got != 0 {
		t.Fatalf("expected no tool_called events on validation failures, got %d", got)
	}

	if got := appender.countByType(trace.EventError); got != len(tests) {
		t.Fatalf("expected %d error events, got %d", len(tests), got)
	}
}

func TestToolEventCorrelation(t *testing.T) {
	r := NewRegistry()

	echo := NewTypedTool("echo", func(_ context.Context, input echoInput) (map[string]any, error) {
		return map[string]any{"text": strings.ToUpper(input.Text)}, nil
	}, func(input echoInput) error {
		if strings.TrimSpace(input.Text) == "" {
			return fmt.Errorf("text is required")
		}
		return nil
	})

	timeoutTool := NewTypedTool("timeout", func(_ context.Context, _ struct{}) (map[string]any, error) {
		return nil, NewClassifiedError("timeout", fmt.Errorf("deadline exceeded"))
	}, nil)

	if err := r.Register(echo); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}
	if err := r.Register(timeoutTool); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}

	appender := &recordingAppender{}
	executor, err := NewExecutor("run-1", r, []string{"echo", "timeout"}, appender)
	if err != nil {
		t.Fatalf("NewExecutor returned error: %v", err)
	}

	first, err := executor.Execute(context.Background(), Call{
		ID:   "call-1",
		Tool: "echo",
		Input: map[string]any{
			"text": "hello",
		},
	})
	if err != nil {
		t.Fatalf("Execute returned error for successful call: %v", err)
	}
	if !first.Succeeded() {
		t.Fatalf("expected successful outcome, got failure: %+v", first.Failure)
	}
	if first.Output["text"] != "HELLO" {
		t.Fatalf("unexpected output: %#v", first.Output)
	}

	second, err := executor.Execute(context.Background(), Call{ID: "call-2", Tool: "timeout", Input: map[string]any{}})
	if err != nil {
		t.Fatalf("Execute returned error for failing tool call: %v", err)
	}
	if second.Succeeded() {
		t.Fatalf("expected failure outcome, got %#v", second.Output)
	}
	if second.Failure.Classification != "timeout" {
		t.Fatalf("unexpected failure classification: %#v", second.Failure)
	}

	if len(appender.events) != 4 {
		t.Fatalf("expected 4 tool lifecycle events, got %d", len(appender.events))
	}

	if appender.events[0].Type != trace.EventToolCalled || appender.events[1].Type != trace.EventToolResult {
		t.Fatalf("unexpected first event pair types: %s, %s", appender.events[0].Type, appender.events[1].Type)
	}
	if appender.events[2].Type != trace.EventToolCalled || appender.events[3].Type != trace.EventToolResult {
		t.Fatalf("unexpected second event pair types: %s, %s", appender.events[2].Type, appender.events[3].Type)
	}

	assertCorrelatedPair(t, appender.events[0], appender.events[1], "call-1", "echo")
	assertCorrelatedPair(t, appender.events[2], appender.events[3], "call-2", "timeout")

	failurePayload, ok := appender.events[3].Payload["failure"].(map[string]any)
	if !ok {
		t.Fatalf("expected failure payload object, got %T", appender.events[3].Payload["failure"])
	}
	if failurePayload["classification"] != "timeout" {
		t.Fatalf("unexpected failure payload: %#v", failurePayload)
	}
}

func assertCorrelatedPair(t *testing.T, called trace.Event, result trace.Event, wantCallID, wantTool string) {
	t.Helper()

	if called.RunID != result.RunID {
		t.Fatalf("run id mismatch: called=%s result=%s", called.RunID, result.RunID)
	}

	calledID, _ := called.Payload["call_id"].(string)
	resultID, _ := result.Payload["call_id"].(string)
	if calledID != wantCallID || resultID != wantCallID {
		t.Fatalf("unexpected call_id correlation: called=%q result=%q want=%q", calledID, resultID, wantCallID)
	}

	calledTool, _ := called.Payload["tool_name"].(string)
	resultTool, _ := result.Payload["tool_name"].(string)
	if calledTool != wantTool || resultTool != wantTool {
		t.Fatalf("unexpected tool name correlation: called=%q result=%q want=%q", calledTool, resultTool, wantTool)
	}
}
