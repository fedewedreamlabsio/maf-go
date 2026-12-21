package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

type kvInput struct {
	Operation string  `json:"operation"`
	Key       string  `json:"key"`
	Value     *string `json:"value,omitempty"`
}

type kvState struct {
	mu     sync.RWMutex
	values map[string]string
}

func NewKVTool() Tool {
	state := &kvState{values: map[string]string{}}
	return NewTypedTool("kv", state.invoke, state.validate)
}

func (s *kvState) validate(input kvInput) error {
	op := strings.TrimSpace(input.Operation)
	switch op {
	case "get":
		// no-op
	case "set":
		if input.Value == nil {
			return fmt.Errorf("value is required for set operation")
		}
	default:
		return fmt.Errorf("operation must be one of: get, set")
	}

	if strings.TrimSpace(input.Key) == "" {
		return fmt.Errorf("key is required")
	}

	return nil
}

func (s *kvState) invoke(_ context.Context, input kvInput) (map[string]any, error) {
	op := strings.TrimSpace(input.Operation)
	key := strings.TrimSpace(input.Key)

	switch op {
	case "set":
		value := ""
		if input.Value != nil {
			value = *input.Value
		}

		s.mu.Lock()
		s.values[key] = value
		s.mu.Unlock()

		return map[string]any{
			"operation": "set",
			"key":       key,
			"ok":        true,
		}, nil
	case "get":
		s.mu.RLock()
		value, exists := s.values[key]
		s.mu.RUnlock()

		if !exists {
			return map[string]any{
				"operation": "get",
				"key":       key,
				"found":     false,
			}, nil
		}

		return map[string]any{
			"operation": "get",
			"key":       key,
			"found":     true,
			"value":     value,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported operation %q", op)
	}
}
