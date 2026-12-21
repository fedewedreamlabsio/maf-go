package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/tools"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

var ErrEmptyInput = errors.New("input is required")
var ErrAdapterRequired = errors.New("model adapter is required")
var ErrNoFinalOutput = errors.New("model response did not include final output")
var ErrToolingNotConfigured = errors.New("tooling is not configured")
var ErrDuplicateToolCallID = errors.New("duplicate tool call id")
var ErrMaxStepsExceeded = errors.New("max steps exhausted")
var ErrTokenBudgetExceeded = errors.New("token budget exhausted")
var ErrElapsedTimeExceeded = errors.New("elapsed time exhausted")
var ErrInvalidModelAction = errors.New("invalid model action")

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Budgets struct {
	MaxSteps  int           `json:"max_steps"`
	MaxTokens int           `json:"max_tokens"`
	Timeout   time.Duration `json:"timeout"`
}

type State struct {
	Messages  []Message          `json:"messages,omitempty"`
	Scratch   map[string]any     `json:"scratch,omitempty"`
	Artifacts map[string]string  `json:"artifacts,omitempty"`
	Vars      map[string]string  `json:"vars,omitempty"`
	Budgets   Budgets            `json:"budgets,omitempty"`
	Meta      map[string]any     `json:"meta,omitempty"`
	Tags      map[string]string  `json:"tags,omitempty"`
	Flags     map[string]bool    `json:"flags,omitempty"`
	Numbers   map[string]float64 `json:"numbers,omitempty"`
}

type Result struct {
	FinalOutput string `json:"final_output"`
	State       State  `json:"state"`
}

type ModelRequest struct {
	Messages []Message `json:"messages"`
}

type ToolCall struct {
	CallID    string         `json:"call_id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type ModelUsage struct {
	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
}

type ModelResponse struct {
	AssistantText []string   `json:"assistant_text,omitempty"`
	ToolCalls     []ToolCall `json:"tool_calls,omitempty"`
	ActionKind    string     `json:"action_kind,omitempty"`
	Usage         ModelUsage `json:"usage,omitempty"`
}

type ModelAdapter interface {
	Complete(ctx context.Context, req ModelRequest) (ModelResponse, error)
}

type EventAppender interface {
	Append(event trace.Event) error
}

type Option func(*AgentRuntime)

type AgentRuntime struct {
	adapter       ModelAdapter
	runID         string
	recorder      EventAppender
	toolRegistry  *tools.Registry
	toolAllowlist []string
}

func New(opts ...Option) *AgentRuntime {
	runtime := &AgentRuntime{
		runID: newRunID(),
	}

	for _, opt := range opts {
		if opt != nil {
			opt(runtime)
		}
	}

	return runtime
}

func WithAdapter(adapter ModelAdapter) Option {
	return func(runtime *AgentRuntime) {
		if runtime == nil {
			return
		}
		runtime.adapter = adapter
	}
}

func WithRunID(runID string) Option {
	return func(runtime *AgentRuntime) {
		if runtime == nil {
			return
		}
		runtime.runID = strings.TrimSpace(runID)
	}
}

func WithEventAppender(recorder EventAppender) Option {
	return func(runtime *AgentRuntime) {
		if runtime == nil {
			return
		}
		runtime.recorder = recorder
	}
}

func WithTooling(registry *tools.Registry, allowlist []string) Option {
	return func(runtime *AgentRuntime) {
		if runtime == nil {
			return
		}

		runtime.toolRegistry = registry
		runtime.toolAllowlist = normalizeAllowlist(allowlist)
	}
}

func (r *AgentRuntime) Run(ctx context.Context, input string, state State) (Result, error) {
	if r == nil {
		r = New()
	}

	if ctx == nil {
		ctx = context.Background()
	}

	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	default:
	}

	if strings.TrimSpace(input) == "" {
		return Result{}, ErrEmptyInput
	}

	if r.adapter == nil {
		return Result{}, ErrAdapterRequired
	}

	nextState := cloneState(state)
	runID := r.normalizedRunID()
	start := time.Now().UTC()
	runCtx := ctx

	if nextState.Budgets.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, nextState.Budgets.Timeout)
		defer cancel()
	}

	if err := r.appendEvent(runID, trace.EventRunStarted, map[string]any{
		"input": strings.TrimSpace(input),
	}); err != nil {
		return Result{}, err
	}

	nextState.Messages = append(nextState.Messages, Message{Role: "user", Content: input})

	toolExecutor, err := r.newToolExecutor(runID)
	if err != nil {
		if appendErr := r.appendError(runID, err, map[string]any{"stage": "tool_setup"}); appendErr != nil {
			return Result{}, appendErr
		}
		return Result{State: nextState}, err
	}

	seenToolCallIDs := map[string]struct{}{}
	usedTokens := 0

	for step := 1; ; step++ {
		if err := r.guardPreModelStep(runID, step, usedTokens, nextState.Budgets, start, runCtx, ctx); err != nil {
			return Result{State: nextState}, err
		}

		if err := r.appendEvent(runID, trace.EventModelCalled, map[string]any{
			"step":          step,
			"message_count": len(nextState.Messages),
		}); err != nil {
			return Result{State: nextState}, err
		}

		response, err := r.adapter.Complete(runCtx, ModelRequest{Messages: cloneMessages(nextState.Messages)})
		if err != nil {
			if haltedErr := r.guardContextTermination(runID, step, nextState.Budgets, start, runCtx, ctx); haltedErr != nil {
				return Result{State: nextState}, haltedErr
			}
			if appendErr := r.appendError(runID, err, map[string]any{"step": step}); appendErr != nil {
				return Result{State: nextState}, appendErr
			}
			return Result{State: nextState}, err
		}

		if err := r.guardContextTermination(runID, step, nextState.Budgets, start, runCtx, ctx); err != nil {
			return Result{State: nextState}, err
		}

		assistantText, toolCalls, err := normalizeModelResponse(response)
		if err != nil {
			if appendErr := r.appendError(runID, err, map[string]any{"step": step}); appendErr != nil {
				return Result{State: nextState}, appendErr
			}
			return Result{State: nextState}, err
		}

		usedTokens += response.Usage.total()
		if err := r.guardTokenBudget(runID, step, usedTokens, nextState.Budgets.MaxTokens); err != nil {
			return Result{State: nextState}, err
		}

		if len(toolCalls) == 0 {
			if assistantText == "" {
				if appendErr := r.appendError(runID, ErrNoFinalOutput, map[string]any{"step": step}); appendErr != nil {
					return Result{State: nextState}, appendErr
				}
				return Result{State: nextState}, ErrNoFinalOutput
			}

			nextState.Messages = append(nextState.Messages, Message{Role: "assistant", Content: assistantText})
			if err := r.appendEvent(runID, trace.EventRunFinished, map[string]any{
				"status":       "success",
				"step":         step,
				"final_output": assistantText,
				"tokens_used":  usedTokens,
			}); err != nil {
				return Result{State: nextState}, err
			}

			return Result{
				FinalOutput: assistantText,
				State:       nextState,
			}, nil
		}

		validatedCalls, err := validateToolCalls(toolCalls, seenToolCallIDs)
		if err != nil {
			if appendErr := r.appendError(runID, err, map[string]any{"step": step}); appendErr != nil {
				return Result{State: nextState}, appendErr
			}
			return Result{State: nextState}, err
		}

		if toolExecutor == nil {
			if appendErr := r.appendError(runID, ErrToolingNotConfigured, map[string]any{"step": step}); appendErr != nil {
				return Result{State: nextState}, appendErr
			}
			return Result{State: nextState}, ErrToolingNotConfigured
		}

		executableCalls := make([]tools.Call, 0, len(validatedCalls))
		for _, call := range validatedCalls {
			validatedCall, err := toolExecutor.Validate(tools.Call{
				ID:    call.CallID,
				Tool:  call.Name,
				Input: cloneAnyMap(call.Arguments),
			})
			if err != nil {
				if appendErr := r.appendError(runID, err, map[string]any{"step": step, "call_id": call.CallID}); appendErr != nil {
					return Result{State: nextState}, appendErr
				}
				return Result{State: nextState}, err
			}

			executableCalls = append(executableCalls, tools.Call{
				ID:    validatedCall.ID,
				Tool:  validatedCall.Tool,
				Input: cloneAnyMap(validatedCall.Input),
			})
		}

		for _, call := range validatedCalls {
			seenToolCallIDs[call.CallID] = struct{}{}
		}

		if assistantText != "" {
			nextState.Messages = append(nextState.Messages, Message{Role: "assistant", Content: assistantText})
		}

		for _, call := range executableCalls {
			if err := r.guardContextTermination(runID, step, nextState.Budgets, start, runCtx, ctx); err != nil {
				return Result{State: nextState}, err
			}

			outcome, err := toolExecutor.Execute(runCtx, tools.Call{
				ID:    call.ID,
				Tool:  call.Tool,
				Input: cloneAnyMap(call.Input),
			})
			if err != nil {
				if haltedErr := r.guardContextTermination(runID, step, nextState.Budgets, start, runCtx, ctx); haltedErr != nil {
					return Result{State: nextState}, haltedErr
				}
				if appendErr := r.appendError(runID, err, map[string]any{"step": step, "call_id": call.ID}); appendErr != nil {
					return Result{State: nextState}, appendErr
				}
				return Result{State: nextState}, err
			}

			if !outcome.Succeeded() {
				if haltedErr := r.guardContextTermination(runID, step, nextState.Budgets, start, runCtx, ctx); haltedErr != nil {
					return Result{State: nextState}, haltedErr
				}

				baseErr := fmt.Errorf("tool %q call %q failed: %s", outcome.ToolName, outcome.CallID, outcome.Failure.Message)
				return Result{State: nextState}, tools.NewClassifiedError(outcome.Failure.Classification, baseErr)
			}

			content, err := encodeToolMessage(outcome)
			if err != nil {
				if appendErr := r.appendError(runID, err, map[string]any{"step": step, "call_id": call.ID}); appendErr != nil {
					return Result{State: nextState}, appendErr
				}
				return Result{State: nextState}, err
			}

			nextState.Messages = append(nextState.Messages, Message{Role: "tool", Content: content})
		}
	}
}

func (r *AgentRuntime) normalizedRunID() string {
	runID := strings.TrimSpace(r.runID)
	if runID == "" {
		runID = newRunID()
	}
	return runID
}

func (r *AgentRuntime) newToolExecutor(runID string) (*tools.Executor, error) {
	if r == nil || r.toolRegistry == nil {
		return nil, nil
	}

	executor, err := tools.NewExecutor(runID, r.toolRegistry, normalizeAllowlist(r.toolAllowlist), r.recorder)
	if err != nil {
		return nil, fmt.Errorf("create tool executor: %w", err)
	}

	return executor, nil
}

func (r *AgentRuntime) appendError(runID string, err error, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}

	payload = cloneAnyMap(payload)
	classification := "runtime_error"
	var validationErr *tools.ValidationError
	if errors.Is(err, ErrInvalidModelAction) || errors.As(err, &validationErr) {
		classification = "validation_error"
	}
	payload["classification"] = classification
	payload["message"] = err.Error()

	return r.appendEvent(runID, trace.EventError, payload)
}

func (r *AgentRuntime) guardPreModelStep(runID string, step int, usedTokens int, budgets Budgets, start time.Time, runCtx context.Context, parentCtx context.Context) error {
	if err := r.guardContextTermination(runID, step, budgets, start, runCtx, parentCtx); err != nil {
		return err
	}

	if budgets.MaxSteps > 0 && step > budgets.MaxSteps {
		err := fmt.Errorf("%w: step %d exceeds max %d", ErrMaxStepsExceeded, step, budgets.MaxSteps)
		if appendErr := r.appendRunHalted(runID, step, "max_steps_exhausted", map[string]any{
			"max_steps": budgets.MaxSteps,
			"step":      step,
		}); appendErr != nil {
			return appendErr
		}
		return err
	}

	if err := r.guardTokenBudget(runID, step, usedTokens, budgets.MaxTokens); err != nil {
		return err
	}

	return nil
}

func (r *AgentRuntime) guardTokenBudget(runID string, step int, usedTokens int, maxTokens int) error {
	if maxTokens <= 0 || usedTokens <= maxTokens {
		return nil
	}

	err := fmt.Errorf("%w: used %d exceeds max %d", ErrTokenBudgetExceeded, usedTokens, maxTokens)
	if appendErr := r.appendRunHalted(runID, step, "token_budget_exhausted", map[string]any{
		"max_tokens":  maxTokens,
		"tokens_used": usedTokens,
	}); appendErr != nil {
		return appendErr
	}

	return err
}

func (r *AgentRuntime) guardContextTermination(runID string, step int, budgets Budgets, start time.Time, runCtx context.Context, parentCtx context.Context) error {
	if runCtx != nil {
		if err := runCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && budgets.Timeout > 0 && (parentCtx == nil || parentCtx.Err() == nil) {
				elapsed := time.Since(start)
				haltErr := fmt.Errorf("%w: elapsed %s exceeded timeout %s", ErrElapsedTimeExceeded, elapsed.Truncate(time.Millisecond), budgets.Timeout)
				if appendErr := r.appendRunHalted(runID, step, "elapsed_time_exhausted", map[string]any{
					"timeout_ms": budgets.Timeout.Milliseconds(),
					"elapsed_ms": elapsed.Milliseconds(),
				}); appendErr != nil {
					return appendErr
				}
				return haltErr
			}

			reason := "canceled"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "timeout"
			}

			if appendErr := r.appendRunHalted(runID, step, reason, map[string]any{}); appendErr != nil {
				return appendErr
			}

			if parentCtx != nil && parentCtx.Err() != nil {
				return parentCtx.Err()
			}

			return err
		}
	}

	if budgets.Timeout > 0 {
		elapsed := time.Since(start)
		if elapsed >= budgets.Timeout {
			haltErr := fmt.Errorf("%w: elapsed %s exceeded timeout %s", ErrElapsedTimeExceeded, elapsed.Truncate(time.Millisecond), budgets.Timeout)
			if appendErr := r.appendRunHalted(runID, step, "elapsed_time_exhausted", map[string]any{
				"timeout_ms": budgets.Timeout.Milliseconds(),
				"elapsed_ms": elapsed.Milliseconds(),
			}); appendErr != nil {
				return appendErr
			}
			return haltErr
		}
	}

	return nil
}

func (r *AgentRuntime) appendRunHalted(runID string, step int, reason string, extra map[string]any) error {
	payload := map[string]any{
		"status": "halted",
		"step":   step,
		"reason": strings.TrimSpace(reason),
	}

	for key, value := range cloneAnyMap(extra) {
		payload[key] = value
	}

	return r.appendEvent(runID, trace.EventRunFinished, payload)
}

func normalizeModelResponse(response ModelResponse) (string, []ToolCall, error) {
	actionKind := strings.ToLower(strings.TrimSpace(response.ActionKind))
	switch actionKind {
	case "", "final", "tool_calls":
		// supported
	default:
		return "", nil, fmt.Errorf("%w: unknown action kind %q", ErrInvalidModelAction, strings.TrimSpace(response.ActionKind))
	}

	if actionKind == "final" && len(response.ToolCalls) > 0 {
		return "", nil, fmt.Errorf("%w: action_kind %q cannot include tool calls", ErrInvalidModelAction, actionKind)
	}

	if actionKind == "tool_calls" && len(response.ToolCalls) == 0 {
		return "", nil, fmt.Errorf("%w: action_kind %q requires at least one tool call", ErrInvalidModelAction, actionKind)
	}

	assistantText := strings.TrimSpace(strings.Join(response.AssistantText, "\n"))
	if actionKind == "final" && assistantText == "" {
		return "", nil, fmt.Errorf("%w: final action requires assistant text", ErrInvalidModelAction)
	}

	toolCalls := make([]ToolCall, 0, len(response.ToolCalls))
	for _, call := range response.ToolCalls {
		toolCalls = append(toolCalls, ToolCall{
			CallID:    strings.TrimSpace(call.CallID),
			Name:      strings.TrimSpace(call.Name),
			Arguments: cloneAnyMap(call.Arguments),
		})
	}

	return assistantText, toolCalls, nil
}

func validateToolCalls(calls []ToolCall, seen map[string]struct{}) ([]ToolCall, error) {
	if len(calls) == 0 {
		return nil, nil
	}

	pending := make(map[string]struct{}, len(calls))
	validated := make([]ToolCall, 0, len(calls))

	for _, call := range calls {
		callID := strings.TrimSpace(call.CallID)
		if callID == "" {
			return nil, fmt.Errorf("%w: tool call id is required", ErrInvalidModelAction)
		}

		name := strings.TrimSpace(call.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: tool name is required", ErrInvalidModelAction)
		}

		if _, exists := seen[callID]; exists {
			return nil, fmt.Errorf("%w: %w: %s", ErrInvalidModelAction, ErrDuplicateToolCallID, callID)
		}

		if _, exists := pending[callID]; exists {
			return nil, fmt.Errorf("%w: %w: %s", ErrInvalidModelAction, ErrDuplicateToolCallID, callID)
		}
		pending[callID] = struct{}{}

		validated = append(validated, ToolCall{
			CallID:    callID,
			Name:      name,
			Arguments: cloneAnyMap(call.Arguments),
		})
	}

	return validated, nil
}

func (u ModelUsage) total() int {
	total := u.TotalTokens
	if total <= 0 {
		total = u.InputTokens + u.OutputTokens
	}

	if total < 0 {
		return 0
	}

	return total
}

func (r *AgentRuntime) appendEvent(runID, eventType string, payload map[string]any) error {
	if r == nil || r.recorder == nil {
		return nil
	}

	if err := r.recorder.Append(trace.NewEvent(runID, eventType, cloneAnyMap(payload))); err != nil {
		return fmt.Errorf("append %s event: %w", eventType, err)
	}

	return nil
}

func newRunID() string {
	return fmt.Sprintf("run-%d", time.Now().UTC().UnixNano())
}

func normalizeAllowlist(allowlist []string) []string {
	if len(allowlist) == 0 {
		return nil
	}

	normalized := make([]string, 0, len(allowlist))
	for _, name := range allowlist {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		normalized = append(normalized, trimmed)
	}

	return normalized
}

func cloneState(state State) State {
	return State{
		Messages:  cloneMessages(state.Messages),
		Scratch:   cloneAnyMap(state.Scratch),
		Artifacts: cloneStringMap(state.Artifacts),
		Vars:      cloneStringMap(state.Vars),
		Budgets:   state.Budgets,
		Meta:      cloneAnyMap(state.Meta),
		Tags:      cloneStringMap(state.Tags),
		Flags:     cloneBoolMap(state.Flags),
		Numbers:   cloneFloatMap(state.Numbers),
	}
}

func cloneMessages(messages []Message) []Message {
	if len(messages) == 0 {
		return nil
	}

	cloned := make([]Message, len(messages))
	copy(cloned, messages)
	return cloned
}

func cloneAnyMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}

	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = cloneAnyValue(value)
	}

	return cloned
}

func cloneAnySlice(values []any) []any {
	if values == nil {
		return nil
	}

	cloned := make([]any, len(values))
	for i, value := range values {
		cloned[i] = cloneAnyValue(value)
	}

	return cloned
}

func cloneAnyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case []any:
		return cloneAnySlice(typed)
	default:
		return typed
	}
}

func cloneStringMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}

	cloned := make(map[string]string, len(input))
	for key, value := range input {
		cloned[key] = value
	}

	return cloned
}

func cloneBoolMap(input map[string]bool) map[string]bool {
	if input == nil {
		return nil
	}

	cloned := make(map[string]bool, len(input))
	for key, value := range input {
		cloned[key] = value
	}

	return cloned
}

func cloneFloatMap(input map[string]float64) map[string]float64 {
	if input == nil {
		return nil
	}

	cloned := make(map[string]float64, len(input))
	for key, value := range input {
		cloned[key] = value
	}

	return cloned
}

func encodeToolMessage(outcome tools.Outcome) (string, error) {
	payload := map[string]any{
		"call_id":   outcome.CallID,
		"tool_name": outcome.ToolName,
		"output":    cloneAnyMap(outcome.Output),
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode tool message: %w", err)
	}

	return string(raw), nil
}
