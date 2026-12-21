package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/tools"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

type recordingAppender struct {
	events []trace.Event
}

func (a *recordingAppender) Append(event trace.Event) error {
	a.events = append(a.events, event)
	return nil
}

func (a *recordingAppender) countByType(eventType string) int {
	count := 0
	for _, event := range a.events {
		if event.Type == eventType {
			count++
		}
	}
	return count
}

func (a *recordingAppender) terminalCount() int {
	return a.countByType(trace.EventRunFinished) + a.countByType(trace.EventError)
}

type scriptedAdapter struct {
	t         *testing.T
	responses []ModelResponse
	onCall    func(callIndex int, req ModelRequest)
	calls     int
}

func (a *scriptedAdapter) Complete(_ context.Context, req ModelRequest) (ModelResponse, error) {
	if a.onCall != nil {
		a.onCall(a.calls, req)
	}

	if a.calls >= len(a.responses) {
		a.t.Fatalf("adapter received unexpected call %d", a.calls+1)
	}

	response := a.responses[a.calls]
	a.calls++
	return response, nil
}

func TestRunRejectsEmptyInput(t *testing.T) {
	runtime := New(WithAdapter(&scriptedAdapter{t: t, responses: []ModelResponse{{AssistantText: []string{"ok"}}}}))

	_, err := runtime.Run(context.Background(), "   ", State{})
	if !errors.Is(err, ErrEmptyInput) {
		t.Fatalf("expected ErrEmptyInput, got %v", err)
	}
}

func TestRuntimeFinalOnly(t *testing.T) {
	adapter := &scriptedAdapter{
		t: t,
		responses: []ModelResponse{{
			AssistantText: []string{"final answer"},
		}},
		onCall: func(callIndex int, req ModelRequest) {
			if callIndex != 0 {
				t.Fatalf("expected only one model call, got call index %d", callIndex)
			}

			if len(req.Messages) != 2 {
				t.Fatalf("expected initial + user messages, got %d", len(req.Messages))
			}

			if req.Messages[0].Role != "system" || req.Messages[0].Content != "follow rules" {
				t.Fatalf("unexpected first message: %#v", req.Messages[0])
			}

			if req.Messages[1].Role != "user" || req.Messages[1].Content != "hello runtime" {
				t.Fatalf("unexpected second message: %#v", req.Messages[1])
			}
		},
	}

	recorder := &recordingAppender{}
	runtime := New(
		WithAdapter(adapter),
		WithEventAppender(recorder),
		WithRunID("run-final-only"),
	)

	result, err := runtime.Run(context.Background(), "hello runtime", State{
		Messages: []Message{{Role: "system", Content: "follow rules"}},
	})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if result.FinalOutput != "final answer" {
		t.Fatalf("unexpected final output: %q", result.FinalOutput)
	}

	assistantFinalCount := 0
	for _, msg := range result.State.Messages {
		if msg.Role == "assistant" && msg.Content == "final answer" {
			assistantFinalCount++
		}
	}

	if assistantFinalCount != 1 {
		t.Fatalf("expected exactly one final assistant message, got %d", assistantFinalCount)
	}

	if recorder.countByType(trace.EventRunStarted) != 1 {
		t.Fatalf("expected one run_started event, got %d", recorder.countByType(trace.EventRunStarted))
	}

	if recorder.terminalCount() != 1 {
		t.Fatalf("expected exactly one terminal event, got %d", recorder.terminalCount())
	}

	if recorder.events[len(recorder.events)-1].Type != trace.EventRunFinished {
		t.Fatalf("expected run_finished terminal event, got %s", recorder.events[len(recorder.events)-1].Type)
	}
}

func TestRuntimeToolLoop(t *testing.T) {
	registry := tools.NewRegistry()

	var invocations []string
	echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
		Value string `json:"value"`
	}) (map[string]any, error) {
		invocations = append(invocations, input.Value)
		return map[string]any{"echo": input.Value}, nil
	}, func(input struct {
		Value string `json:"value"`
	}) error {
		if strings.TrimSpace(input.Value) == "" {
			return errors.New("value is required")
		}
		return nil
	})

	if err := registry.Register(echoTool); err != nil {
		t.Fatalf("Register returned error: %v", err)
	}

	adapter := &scriptedAdapter{
		t: t,
		responses: []ModelResponse{
			{ToolCalls: []ToolCall{{CallID: "call_1", Name: "echo", Arguments: map[string]any{"value": "first"}}}},
			{ToolCalls: []ToolCall{{CallID: "call_2", Name: "echo", Arguments: map[string]any{"value": "second"}}}},
			{AssistantText: []string{"complete"}},
		},
		onCall: func(callIndex int, req ModelRequest) {
			toolCallIDs, err := extractToolCallIDs(req.Messages)
			if err != nil {
				t.Fatalf("extractToolCallIDs returned error: %v", err)
			}

			switch callIndex {
			case 0:
				if len(toolCallIDs) != 0 {
					t.Fatalf("expected no tool messages on first call, got %#v", toolCallIDs)
				}
			case 1:
				if !reflect.DeepEqual(toolCallIDs, []string{"call_1"}) {
					t.Fatalf("expected first tool result in second call, got %#v", toolCallIDs)
				}
			case 2:
				if !reflect.DeepEqual(toolCallIDs, []string{"call_1", "call_2"}) {
					t.Fatalf("expected both tool results in third call, got %#v", toolCallIDs)
				}
			default:
				t.Fatalf("unexpected model call index %d", callIndex)
			}
		},
	}

	recorder := &recordingAppender{}
	runtime := New(
		WithAdapter(adapter),
		WithRunID("run-tool-loop"),
		WithEventAppender(recorder),
		WithTooling(registry, []string{"echo"}),
	)

	result, err := runtime.Run(context.Background(), "start", State{})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if result.FinalOutput != "complete" {
		t.Fatalf("unexpected final output: %q", result.FinalOutput)
	}

	if adapter.calls != 3 {
		t.Fatalf("expected three model calls, got %d", adapter.calls)
	}

	if !reflect.DeepEqual(invocations, []string{"first", "second"}) {
		t.Fatalf("expected two tool invocations in order, got %#v", invocations)
	}

	if recorder.countByType(trace.EventModelCalled) != 3 {
		t.Fatalf("expected 3 model_called events, got %d", recorder.countByType(trace.EventModelCalled))
	}

	if recorder.countByType(trace.EventToolCalled) != 2 {
		t.Fatalf("expected 2 tool_called events, got %d", recorder.countByType(trace.EventToolCalled))
	}

	if recorder.countByType(trace.EventToolResult) != 2 {
		t.Fatalf("expected 2 tool_result events, got %d", recorder.countByType(trace.EventToolResult))
	}

	if recorder.terminalCount() != 1 {
		t.Fatalf("expected exactly one terminal event, got %d", recorder.terminalCount())
	}
}

func TestRuntimeStateRoundTrip(t *testing.T) {
	adapter := &scriptedAdapter{t: t, responses: []ModelResponse{{AssistantText: []string{"done"}}}}
	runtime := New(WithAdapter(adapter), WithRunID("run-state-roundtrip"))

	initial := State{
		Messages:  []Message{{Role: "system", Content: "preserve me"}},
		Scratch:   map[string]any{"theme": "dark", "nested": map[string]any{"enabled": true}, "values": []any{"a", 2.0}},
		Artifacts: map[string]string{"report": "/tmp/report.txt"},
		Vars:      map[string]string{"mode": "test"},
		Budgets:   Budgets{MaxSteps: 5, MaxTokens: 120, Timeout: 3 * time.Second},
		Meta:      map[string]any{"attempt": 1.0, "source": "unit"},
		Tags:      map[string]string{"team": "runtime"},
		Flags:     map[string]bool{"dry_run": true},
		Numbers:   map[string]float64{"temperature": 0.2},
	}
	originalCopy := cloneState(initial)

	result, err := runtime.Run(context.Background(), "process input", initial)
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if !reflect.DeepEqual(initial, originalCopy) {
		t.Fatalf("expected caller state to remain unchanged, got %#v", initial)
	}

	if !reflect.DeepEqual(result.State.Scratch, initial.Scratch) {
		t.Fatalf("scratch map did not round-trip: got %#v want %#v", result.State.Scratch, initial.Scratch)
	}

	if !reflect.DeepEqual(result.State.Artifacts, initial.Artifacts) {
		t.Fatalf("artifacts map did not round-trip: got %#v want %#v", result.State.Artifacts, initial.Artifacts)
	}

	if !reflect.DeepEqual(result.State.Vars, initial.Vars) {
		t.Fatalf("vars map did not round-trip: got %#v want %#v", result.State.Vars, initial.Vars)
	}

	if !reflect.DeepEqual(result.State.Budgets, initial.Budgets) {
		t.Fatalf("budgets did not round-trip: got %#v want %#v", result.State.Budgets, initial.Budgets)
	}

	if !reflect.DeepEqual(result.State.Meta, initial.Meta) {
		t.Fatalf("meta map did not round-trip: got %#v want %#v", result.State.Meta, initial.Meta)
	}

	if !reflect.DeepEqual(result.State.Tags, initial.Tags) {
		t.Fatalf("tags map did not round-trip: got %#v want %#v", result.State.Tags, initial.Tags)
	}

	if !reflect.DeepEqual(result.State.Flags, initial.Flags) {
		t.Fatalf("flags map did not round-trip: got %#v want %#v", result.State.Flags, initial.Flags)
	}

	if !reflect.DeepEqual(result.State.Numbers, initial.Numbers) {
		t.Fatalf("numbers map did not round-trip: got %#v want %#v", result.State.Numbers, initial.Numbers)
	}

	if len(result.State.Messages) != len(initial.Messages)+2 {
		t.Fatalf("expected initial + user + assistant messages, got %d", len(result.State.Messages))
	}

	if result.State.Messages[0] != initial.Messages[0] {
		t.Fatalf("expected initial message to be preserved, got %#v", result.State.Messages[0])
	}

	if result.State.Messages[len(result.State.Messages)-1].Role != "assistant" || result.State.Messages[len(result.State.Messages)-1].Content != "done" {
		t.Fatalf("expected assistant final message at end, got %#v", result.State.Messages[len(result.State.Messages)-1])
	}
}

func TestToolValidation(t *testing.T) {
	t.Run("runtime validates entire tool-call batch before any side effects", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		hiddenTool := tools.NewTypedTool("hidden", func(_ context.Context, _ struct{}) (map[string]any, error) {
			t.Fatal("hidden tool should never run")
			return map[string]any{"ok": true}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("register echo: %v", err)
		}
		if err := registry.Register(hiddenTool); err != nil {
			t.Fatalf("register hidden: %v", err)
		}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(&scriptedAdapter{t: t, responses: []ModelResponse{{
				ToolCalls: []ToolCall{
					{CallID: "call_ok", Name: "echo", Arguments: map[string]any{"value": "first"}},
					{CallID: "call_bad", Name: "hidden", Arguments: map[string]any{}},
				},
			}}}),
			WithRunID("run-batch-disallowed"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(context.Background(), "start", State{})
		var vErr *tools.ValidationError
		if !errors.As(err, &vErr) {
			t.Fatalf("expected tools.ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != tools.ValidationToolNotAllowed {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected zero tool side effects, got %d echo invocations", echoInvocations)
		}
		if got := recorder.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}
	})

	t.Run("runtime validates later invalid arguments before running earlier valid tools", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("register echo: %v", err)
		}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(&scriptedAdapter{t: t, responses: []ModelResponse{{
				ToolCalls: []ToolCall{
					{CallID: "call_ok", Name: "echo", Arguments: map[string]any{"value": "first"}},
					{CallID: "call_bad", Name: "echo", Arguments: map[string]any{"value": 42}},
				},
			}}}),
			WithRunID("run-batch-invalid-args"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(context.Background(), "start", State{})
		var vErr *tools.ValidationError
		if !errors.As(err, &vErr) {
			t.Fatalf("expected tools.ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != tools.ValidationInvalidArgs {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected zero tool side effects, got %d echo invocations", echoInvocations)
		}
		if got := recorder.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}
	})
}

func TestRuntimeHalts(t *testing.T) {
	t.Run("max steps halt prevents further model calls", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("Register returned error: %v", err)
		}

		adapter := &scriptedAdapter{t: t, responses: []ModelResponse{
			{ToolCalls: []ToolCall{{CallID: "call_1", Name: "echo", Arguments: map[string]any{"value": "first"}}}, Usage: ModelUsage{TotalTokens: 3}},
			{AssistantText: []string{"should not be reached"}, Usage: ModelUsage{TotalTokens: 2}},
		}}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(adapter),
			WithRunID("run-halt-max-steps"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(context.Background(), "start", State{Budgets: Budgets{MaxSteps: 1}})
		if !errors.Is(err, ErrMaxStepsExceeded) {
			t.Fatalf("expected ErrMaxStepsExceeded, got %v", err)
		}

		if adapter.calls != 1 {
			t.Fatalf("expected one model call before max-step halt, got %d", adapter.calls)
		}

		if echoInvocations != 1 {
			t.Fatalf("expected one tool invocation before halt at next step, got %d", echoInvocations)
		}

		terminal := lastEventOfType(t, recorder.events, trace.EventRunFinished)
		if got := terminal.Payload["status"]; got != "halted" {
			t.Fatalf("expected halted status, got %#v", got)
		}
		if got := terminal.Payload["reason"]; got != "max_steps_exhausted" {
			t.Fatalf("expected max_steps_exhausted reason, got %#v", got)
		}
	})

	t.Run("token budget halt stops before tool side effects", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("Register returned error: %v", err)
		}

		adapter := &scriptedAdapter{t: t, responses: []ModelResponse{{
			ToolCalls: []ToolCall{{CallID: "call_1", Name: "echo", Arguments: map[string]any{"value": "token-check"}}},
			Usage:     ModelUsage{InputTokens: 7, OutputTokens: 6},
		}}}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(adapter),
			WithRunID("run-halt-token-budget"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(context.Background(), "start", State{Budgets: Budgets{MaxTokens: 10}})
		if !errors.Is(err, ErrTokenBudgetExceeded) {
			t.Fatalf("expected ErrTokenBudgetExceeded, got %v", err)
		}

		if adapter.calls != 1 {
			t.Fatalf("expected one model call before token-budget halt, got %d", adapter.calls)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected no tool execution after token-budget halt, got %d", echoInvocations)
		}

		if recorder.countByType(trace.EventToolCalled) != 0 {
			t.Fatalf("expected no tool_called events when token budget halts first")
		}

		terminal := lastEventOfType(t, recorder.events, trace.EventRunFinished)
		if got := terminal.Payload["status"]; got != "halted" {
			t.Fatalf("expected halted status, got %#v", got)
		}
		if got := terminal.Payload["reason"]; got != "token_budget_exhausted" {
			t.Fatalf("expected token_budget_exhausted reason, got %#v", got)
		}
	})

	t.Run("elapsed time halt stops after long model call", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("Register returned error: %v", err)
		}

		adapter := &scriptedAdapter{
			t: t,
			responses: []ModelResponse{{
				ToolCalls: []ToolCall{{CallID: "call_1", Name: "echo", Arguments: map[string]any{"value": "slow"}}},
				Usage:     ModelUsage{TotalTokens: 2},
			}},
			onCall: func(callIndex int, _ ModelRequest) {
				if callIndex == 0 {
					time.Sleep(50 * time.Millisecond)
				}
			},
		}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(adapter),
			WithRunID("run-halt-elapsed-time"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(context.Background(), "start", State{Budgets: Budgets{Timeout: 10 * time.Millisecond}})
		if !errors.Is(err, ErrElapsedTimeExceeded) {
			t.Fatalf("expected ErrElapsedTimeExceeded, got %v", err)
		}

		if adapter.calls != 1 {
			t.Fatalf("expected one model call before elapsed-time halt, got %d", adapter.calls)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected no tool execution after elapsed-time halt, got %d", echoInvocations)
		}

		terminal := lastEventOfType(t, recorder.events, trace.EventRunFinished)
		if got := terminal.Payload["status"]; got != "halted" {
			t.Fatalf("expected halted status, got %#v", got)
		}
		if got := terminal.Payload["reason"]; got != "elapsed_time_exhausted" {
			t.Fatalf("expected elapsed_time_exhausted reason, got %#v", got)
		}
	})
}

func TestRuntimeStateRoundTripPreservesNilMaps(t *testing.T) {
	adapter := &scriptedAdapter{t: t, responses: []ModelResponse{{AssistantText: []string{"done"}}}}
	runtime := New(WithAdapter(adapter), WithRunID("run-state-roundtrip-nil"))

	result, err := runtime.Run(context.Background(), "process input", State{})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if result.State.Scratch != nil {
		t.Fatalf("expected nil scratch map, got %#v", result.State.Scratch)
	}
	if result.State.Artifacts != nil {
		t.Fatalf("expected nil artifacts map, got %#v", result.State.Artifacts)
	}
	if result.State.Vars != nil {
		t.Fatalf("expected nil vars map, got %#v", result.State.Vars)
	}
	if result.State.Meta != nil {
		t.Fatalf("expected nil meta map, got %#v", result.State.Meta)
	}
	if result.State.Tags != nil {
		t.Fatalf("expected nil tags map, got %#v", result.State.Tags)
	}
	if result.State.Flags != nil {
		t.Fatalf("expected nil flags map, got %#v", result.State.Flags)
	}
	if result.State.Numbers != nil {
		t.Fatalf("expected nil numbers map, got %#v", result.State.Numbers)
	}
}

func TestInvalidActionRejection(t *testing.T) {
	t.Run("unknown action kind is rejected with no tool side effects", func(t *testing.T) {
		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(&scriptedAdapter{t: t, responses: []ModelResponse{{ActionKind: "mystery_action"}}}),
			WithRunID("run-invalid-action-kind"),
			WithEventAppender(recorder),
		)

		result, err := runtime.Run(context.Background(), "start", State{})
		if !errors.Is(err, ErrInvalidModelAction) {
			t.Fatalf("expected ErrInvalidModelAction, got %v", err)
		}

		if recorder.countByType(trace.EventToolCalled) != 0 {
			t.Fatalf("expected no tool_called events for invalid action kind")
		}

		if len(result.State.Messages) != 1 || result.State.Messages[0].Role != "user" {
			t.Fatalf("expected only user message in state after invalid action, got %#v", result.State.Messages)
		}
	})

	t.Run("malformed tool request rejects whole action batch before execution", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("Register returned error: %v", err)
		}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(&scriptedAdapter{t: t, responses: []ModelResponse{{
				AssistantText: []string{"thinking"},
				ToolCalls: []ToolCall{
					{CallID: "call_ok", Name: "echo", Arguments: map[string]any{"value": "first"}},
					{Name: "echo", Arguments: map[string]any{"value": "broken"}},
				},
			}}}),
			WithRunID("run-invalid-tool-request"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		result, err := runtime.Run(context.Background(), "start", State{})
		if !errors.Is(err, ErrInvalidModelAction) {
			t.Fatalf("expected ErrInvalidModelAction, got %v", err)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected malformed tool batch to prevent side effects, got %d invocations", echoInvocations)
		}

		if recorder.countByType(trace.EventToolCalled) != 0 {
			t.Fatalf("expected no tool_called events for malformed request")
		}

		if len(result.State.Messages) != 1 || result.State.Messages[0].Role != "user" {
			t.Fatalf("expected only user message in state after malformed action, got %#v", result.State.Messages)
		}
	})
}

func TestRuntimeCancellation(t *testing.T) {
	t.Run("caller cancellation halts before tool execution and never reports success", func(t *testing.T) {
		registry := tools.NewRegistry()
		echoInvocations := 0

		echoTool := tools.NewTypedTool("echo", func(_ context.Context, input struct {
			Value string `json:"value"`
		}) (map[string]any, error) {
			echoInvocations++
			return map[string]any{"echo": input.Value}, nil
		}, nil)

		if err := registry.Register(echoTool); err != nil {
			t.Fatalf("Register returned error: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		adapter := &scriptedAdapter{
			t: t,
			responses: []ModelResponse{{
				ToolCalls: []ToolCall{{CallID: "call_1", Name: "echo", Arguments: map[string]any{"value": "should-not-run"}}},
			}},
			onCall: func(callIndex int, _ ModelRequest) {
				if callIndex == 0 {
					cancel()
				}
			},
		}

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(adapter),
			WithRunID("run-cancel"),
			WithEventAppender(recorder),
			WithTooling(registry, []string{"echo"}),
		)

		_, err := runtime.Run(ctx, "start", State{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}

		if adapter.calls != 1 {
			t.Fatalf("expected one model call before cancellation halt, got %d", adapter.calls)
		}

		if echoInvocations != 0 {
			t.Fatalf("expected no tool side effects after cancellation, got %d", echoInvocations)
		}

		terminal := lastEventOfType(t, recorder.events, trace.EventRunFinished)
		if got := terminal.Payload["status"]; got != "halted" {
			t.Fatalf("expected halted status, got %#v", got)
		}
		if got := terminal.Payload["reason"]; got != "canceled" {
			t.Fatalf("expected canceled reason, got %#v", got)
		}
		if got := terminal.Payload["status"]; got == "success" {
			t.Fatalf("expected non-success terminal status after cancellation")
		}
	})

	t.Run("context deadline halts without reporting success", func(t *testing.T) {
		adapter := &scriptedAdapter{
			t: t,
			responses: []ModelResponse{{
				AssistantText: []string{"late response"},
			}},
			onCall: func(callIndex int, _ ModelRequest) {
				if callIndex == 0 {
					time.Sleep(40 * time.Millisecond)
				}
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()

		recorder := &recordingAppender{}
		runtime := New(
			WithAdapter(adapter),
			WithRunID("run-deadline"),
			WithEventAppender(recorder),
		)

		_, err := runtime.Run(ctx, "start", State{})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}

		if adapter.calls != 1 {
			t.Fatalf("expected one model call before deadline halt, got %d", adapter.calls)
		}

		terminal := lastEventOfType(t, recorder.events, trace.EventRunFinished)
		if got := terminal.Payload["status"]; got != "halted" {
			t.Fatalf("expected halted status, got %#v", got)
		}
		if got := terminal.Payload["reason"]; got != "timeout" {
			t.Fatalf("expected timeout reason, got %#v", got)
		}
		if got := terminal.Payload["status"]; got == "success" {
			t.Fatalf("expected non-success terminal status after deadline")
		}
	})
}

func lastEventOfType(t *testing.T, events []trace.Event, eventType string) trace.Event {
	t.Helper()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == eventType {
			return events[i]
		}
	}
	t.Fatalf("expected event type %s, got events %#v", eventType, events)
	return trace.Event{}
}

func extractToolCallIDs(messages []Message) ([]string, error) {
	callIDs := make([]string, 0)
	for _, message := range messages {
		if message.Role != "tool" {
			continue
		}

		decoded := map[string]any{}
		if err := json.Unmarshal([]byte(message.Content), &decoded); err != nil {
			return nil, err
		}

		callID, _ := decoded["call_id"].(string)
		callIDs = append(callIDs, callID)
	}

	return callIDs, nil
}
