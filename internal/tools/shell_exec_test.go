package tools

import (
	"context"
	"testing"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestShellExec(t *testing.T) {
	t.Run("completed non-zero preserves stdout stderr and exit status", func(t *testing.T) {
		r := NewRegistry()
		if err := r.Register(NewShellExecTool()); err != nil {
			t.Fatalf("register shell tool: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-shell", r, []string{"shell.exec"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		outcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-1",
			Tool: "shell.exec",
			Input: map[string]any{
				"command": "sh",
				"args":    []any{"-c", "printf 'out'; printf 'err' >&2; exit 7"},
			},
		})
		if err != nil {
			t.Fatalf("execute shell.exec: %v", err)
		}
		if !outcome.Succeeded() {
			t.Fatalf("expected successful outcome, got failure: %+v", outcome.Failure)
		}

		if got := outcome.Output["stdout"]; got != "out" {
			t.Fatalf("unexpected stdout: %#v", got)
		}
		if got := outcome.Output["stderr"]; got != "err" {
			t.Fatalf("unexpected stderr: %#v", got)
		}
		if got := numericAsInt(t, outcome.Output["exit_status"]); got != 7 {
			t.Fatalf("unexpected exit_status: %d", got)
		}

		if len(appender.events) != 2 {
			t.Fatalf("expected 2 events, got %d", len(appender.events))
		}
		if appender.events[0].Type != trace.EventToolCalled || appender.events[1].Type != trace.EventToolResult {
			t.Fatalf("unexpected event order: %s, %s", appender.events[0].Type, appender.events[1].Type)
		}
		if status, _ := appender.events[1].Payload["status"].(string); status != "success" {
			t.Fatalf("unexpected tool_result status: %#v", appender.events[1].Payload["status"])
		}
	})

	t.Run("timeout is a classified failure and returns quickly", func(t *testing.T) {
		r := NewRegistry()
		if err := r.Register(NewShellExecTool()); err != nil {
			t.Fatalf("register shell tool: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-shell", r, []string{"shell.exec"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		start := time.Now()
		outcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-2",
			Tool: "shell.exec",
			Input: map[string]any{
				"command":    "sh",
				"args":       []any{"-c", "sleep 5"},
				"timeout_ms": 75,
			},
		})
		if err != nil {
			t.Fatalf("execute shell.exec: %v", err)
		}

		if outcome.Succeeded() {
			t.Fatalf("expected failure outcome, got output: %#v", outcome.Output)
		}
		if got := outcome.Failure.Classification; got != "timeout" {
			t.Fatalf("unexpected failure classification: %q", got)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("timeout command took too long: %s", elapsed)
		}

		if len(appender.events) != 2 {
			t.Fatalf("expected 2 events, got %d", len(appender.events))
		}
		if appender.events[1].Type != trace.EventToolResult {
			t.Fatalf("unexpected terminal event type: %s", appender.events[1].Type)
		}
		if status, _ := appender.events[1].Payload["status"].(string); status != "failure" {
			t.Fatalf("unexpected tool_result status: %#v", appender.events[1].Payload["status"])
		}
	})

	t.Run("caller cancellation is a classified failure and returns quickly", func(t *testing.T) {
		r := NewRegistry()
		if err := r.Register(NewShellExecTool()); err != nil {
			t.Fatalf("register shell tool: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-shell", r, []string{"shell.exec"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() {
			time.Sleep(75 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		outcome, err := executor.Execute(ctx, Call{
			ID:   "call-3",
			Tool: "shell.exec",
			Input: map[string]any{
				"command": "sh",
				"args":    []any{"-c", "sleep 5"},
			},
		})
		if err != nil {
			t.Fatalf("execute shell.exec: %v", err)
		}

		if outcome.Succeeded() {
			t.Fatalf("expected failure outcome, got output: %#v", outcome.Output)
		}
		if got := outcome.Failure.Classification; got != "cancellation" {
			t.Fatalf("unexpected failure classification: %q", got)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("cancelled command took too long: %s", elapsed)
		}
	})
}

func numericAsInt(t *testing.T, value any) int {
	t.Helper()

	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	default:
		t.Fatalf("unexpected numeric value type: %T", value)
		return 0
	}
}
