package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

type ValidationCode string

const (
	ValidationInvalidCallID   ValidationCode = "invalid_call_id"
	ValidationInvalidToolName ValidationCode = "invalid_tool_name"
	ValidationUnknownTool     ValidationCode = "unknown_tool"
	ValidationToolNotAllowed  ValidationCode = "tool_not_allowed"
	ValidationInvalidArgs     ValidationCode = "invalid_arguments"
)

type ValidationError struct {
	Code     ValidationCode
	ToolName string
	Message  string
}

func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}

	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "validation failed"
	}

	if name := strings.TrimSpace(e.ToolName); name != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, name, msg)
	}

	return fmt.Sprintf("%s: %s", e.Code, msg)
}

func newValidationError(code ValidationCode, toolName, message string) error {
	return &ValidationError{
		Code:     code,
		ToolName: strings.TrimSpace(toolName),
		Message:  strings.TrimSpace(message),
	}
}

type Failure struct {
	Classification string `json:"classification"`
	Message        string `json:"message"`
}

type Outcome struct {
	CallID   string         `json:"call_id"`
	ToolName string         `json:"tool_name"`
	Input    map[string]any `json:"input"`
	Output   map[string]any `json:"output,omitempty"`
	Failure  *Failure       `json:"failure,omitempty"`
}

func (o Outcome) Succeeded() bool {
	return o.Failure == nil
}

type Call struct {
	ID    string         `json:"id"`
	Tool  string         `json:"tool"`
	Input map[string]any `json:"input"`
}

type ValidatedCall struct {
	ID    string
	Tool  string
	Input map[string]any

	resolved Tool
}

type EventAppender interface {
	Append(event trace.Event) error
}

type Executor struct {
	runID     string
	registry  *Registry
	allowlist map[string]struct{}
	recorder  EventAppender
}

func NewExecutor(runID string, registry *Registry, allowlist []string, recorder EventAppender) (*Executor, error) {
	if registry == nil {
		return nil, fmt.Errorf("registry is required")
	}

	if recorder != nil && strings.TrimSpace(runID) == "" {
		return nil, fmt.Errorf("run id is required when event recorder is configured")
	}

	allowed := make(map[string]struct{}, len(allowlist))
	for _, name := range allowlist {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		allowed[trimmed] = struct{}{}
	}

	return &Executor{
		runID:     strings.TrimSpace(runID),
		registry:  registry,
		allowlist: allowed,
		recorder:  recorder,
	}, nil
}

func (e *Executor) Validate(call Call) (ValidatedCall, error) {
	if e == nil {
		return ValidatedCall{}, fmt.Errorf("executor is nil")
	}

	callID := strings.TrimSpace(call.ID)
	if callID == "" {
		return ValidatedCall{}, newValidationError(ValidationInvalidCallID, call.Tool, "call id is required")
	}

	toolName := strings.TrimSpace(call.Tool)
	if toolName == "" {
		return ValidatedCall{}, newValidationError(ValidationInvalidToolName, call.Tool, "tool name is required")
	}

	tool, exists := e.registry.Lookup(toolName)
	if !exists {
		return ValidatedCall{}, newValidationError(ValidationUnknownTool, toolName, "tool is not registered")
	}

	if _, ok := e.allowlist[toolName]; !ok {
		return ValidatedCall{}, newValidationError(ValidationToolNotAllowed, toolName, "tool is not in active allowlist")
	}

	normalizedInput, err := tool.Validate(cloneMap(call.Input))
	if err != nil {
		return ValidatedCall{}, newValidationError(ValidationInvalidArgs, toolName, err.Error())
	}

	return ValidatedCall{
		ID:       callID,
		Tool:     toolName,
		Input:    cloneMap(normalizedInput),
		resolved: tool,
	}, nil
}

func (e *Executor) Execute(ctx context.Context, call Call) (Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	validated, err := e.Validate(call)
	if err != nil {
		if appendErr := e.appendValidationError(call, err); appendErr != nil {
			return Outcome{}, appendErr
		}
		return Outcome{}, err
	}

	if err := e.appendToolCalled(validated); err != nil {
		return Outcome{}, err
	}

	output, invokeErr := validated.resolved.Invoke(ctx, cloneMap(validated.Input))
	outcome := Outcome{
		CallID:   validated.ID,
		ToolName: validated.Tool,
		Input:    cloneMap(validated.Input),
	}

	if invokeErr != nil {
		outcome.Failure = &Failure{
			Classification: classifyFailure(invokeErr),
			Message:        invokeErr.Error(),
		}
	} else {
		outcome.Output = cloneMap(output)
	}

	if err := e.appendToolResult(outcome); err != nil {
		return Outcome{}, err
	}

	return outcome, nil
}

func (e *Executor) appendToolCalled(call ValidatedCall) error {
	payload := map[string]any{
		"call_id":   call.ID,
		"tool_name": call.Tool,
		"input":     cloneMap(call.Input),
	}

	return e.appendTraceEvent(trace.EventToolCalled, payload)
}

func (e *Executor) appendToolResult(outcome Outcome) error {
	payload := map[string]any{
		"call_id":   outcome.CallID,
		"tool_name": outcome.ToolName,
		"input":     cloneMap(outcome.Input),
	}

	if outcome.Succeeded() {
		payload["status"] = "success"
		payload["output"] = cloneMap(outcome.Output)
	} else {
		payload["status"] = "failure"
		payload["failure"] = map[string]any{
			"classification": outcome.Failure.Classification,
			"message":        outcome.Failure.Message,
		}
	}

	return e.appendTraceEvent(trace.EventToolResult, payload)
}

func (e *Executor) appendValidationError(call Call, validationErr error) error {
	payload := map[string]any{
		"call_id":        strings.TrimSpace(call.ID),
		"tool_name":      strings.TrimSpace(call.Tool),
		"classification": "validation_error",
		"message":        validationErr.Error(),
	}

	if vErr, ok := validationErr.(*ValidationError); ok {
		payload["code"] = string(vErr.Code)
	}

	return e.appendTraceEvent(trace.EventError, payload)
}

func (e *Executor) appendTraceEvent(eventType string, payload map[string]any) error {
	if e == nil || e.recorder == nil {
		return nil
	}

	event := trace.NewEvent(e.runID, eventType, payload)
	if err := e.recorder.Append(event); err != nil {
		return fmt.Errorf("append %s event: %w", eventType, err)
	}

	return nil
}

type classifiedError interface {
	error
	FailureClassification() string
}

type ClassifiedError struct {
	Classification string
	Err            error
}

func (e *ClassifiedError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ClassifiedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *ClassifiedError) FailureClassification() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Classification)
}

func NewClassifiedError(classification string, err error) error {
	if err == nil {
		return nil
	}

	return &ClassifiedError{
		Classification: strings.TrimSpace(classification),
		Err:            err,
	}
}

func classifyFailure(err error) string {
	var classified classifiedError
	if errors.As(err, &classified) {
		if value := strings.TrimSpace(classified.FailureClassification()); value != "" {
			return value
		}
	}

	return "tool_error"
}

func cloneMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}

	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = cloneValue(value)
	}

	return cloned
}

func cloneSlice(values []any) []any {
	cloned := make([]any, len(values))
	for i, value := range values {
		cloned[i] = cloneValue(value)
	}
	return cloned
}

func cloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		return cloneSlice(typed)
	default:
		return value
	}
}
