package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type TypedInvoker[T any] func(ctx context.Context, input T) (map[string]any, error)
type TypedValidator[T any] func(input T) error

func NewTypedTool[T any](name string, invoke TypedInvoker[T], validate TypedValidator[T]) Tool {
	return typedTool[T]{
		name:     strings.TrimSpace(name),
		invoke:   invoke,
		validate: validate,
	}
}

type typedTool[T any] struct {
	name     string
	invoke   TypedInvoker[T]
	validate TypedValidator[T]
}

func (t typedTool[T]) Name() string {
	return t.name
}

func (t typedTool[T]) Validate(input map[string]any) (map[string]any, error) {
	typedInput, err := decodeStrict[T](input)
	if err != nil {
		return nil, err
	}

	if t.validate != nil {
		if err := t.validate(typedInput); err != nil {
			return nil, err
		}
	}

	return toMap(typedInput)
}

func (t typedTool[T]) Invoke(ctx context.Context, input map[string]any) (map[string]any, error) {
	if t.invoke == nil {
		return nil, fmt.Errorf("tool %q invoke function is required", t.name)
	}

	typedInput, err := decodeStrict[T](input)
	if err != nil {
		return nil, err
	}

	if t.validate != nil {
		if err := t.validate(typedInput); err != nil {
			return nil, err
		}
	}

	output, err := t.invoke(ctx, typedInput)
	if err != nil {
		return nil, err
	}

	if output == nil {
		return map[string]any{}, nil
	}

	return output, nil
}

func decodeStrict[T any](input map[string]any) (T, error) {
	if input == nil {
		input = map[string]any{}
	}

	raw, err := json.Marshal(input)
	if err != nil {
		var zero T
		return zero, fmt.Errorf("encode tool input: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var typedInput T
	if err := dec.Decode(&typedInput); err != nil {
		var zero T
		return zero, fmt.Errorf("decode tool input: %w", err)
	}

	if dec.More() {
		var zero T
		return zero, fmt.Errorf("decode tool input: unexpected trailing content")
	}

	return typedInput, nil
}

func toMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode tool input: %w", err)
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode normalized tool input: %w", err)
	}

	if out == nil {
		return map[string]any{}, nil
	}

	return out, nil
}
