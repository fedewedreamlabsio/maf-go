package trace

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEventJSONLMarshalsRequiredFields(t *testing.T) {
	event := Event{
		RunID: "run-123",
		TS:    time.Date(2026, 3, 5, 22, 10, 0, 0, time.UTC),
		Type:  EventToolCalled,
		Payload: map[string]any{
			"tool_name": "fs.read",
			"input":     map[string]any{"path": "./foo.txt"},
		},
	}

	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("Marshal returned error: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal returned error: %v", err)
	}

	for _, key := range []string{"run_id", "ts", "type", "payload"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing key %q in marshaled event", key)
		}
	}
}

func TestEventJSONLPayloadSupportsNormalizedModelAndToolShapes(t *testing.T) {
	raw := []byte(`{"run_id":"run-abc","ts":"2026-03-05T22:10:00Z","type":"tool_result","payload":{"model":{"id":"resp_1","usage":{"input_tokens":12,"output_tokens":4}},"tool":{"name":"kv","input":{"operation":"set","key":"k","value":"v"},"output":{"ok":true}}}}`)

	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal returned error: %v", err)
	}

	tool, ok := decoded.Payload["tool"].(map[string]any)
	if !ok {
		t.Fatalf("expected tool payload object, got %T", decoded.Payload["tool"])
	}

	if tool["name"] != "kv" {
		t.Fatalf("unexpected tool name: %v", tool["name"])
	}
}
