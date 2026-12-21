package trace

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTraceStoreAppendOnlyPreservesEmissionOrder(t *testing.T) {
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")

	writer, err := OpenStore(eventsPath)
	if err != nil {
		t.Fatalf("OpenStore returned error: %v", err)
	}

	runID := "run-trace-1"
	events := []Event{
		{
			RunID: runID,
			TS:    time.Date(2026, 3, 5, 22, 0, 0, 0, time.UTC),
			Type:  EventRunStarted,
			Payload: map[string]any{
				"input": "hello",
			},
		},
		{
			RunID: runID,
			TS:    time.Date(2026, 3, 5, 22, 0, 1, 0, time.UTC),
			Type:  EventModelCalled,
			Payload: map[string]any{
				"messages": []map[string]any{{"role": "user", "content": "hello"}},
			},
		},
		{
			RunID: runID,
			TS:    time.Date(2026, 3, 5, 22, 0, 2, 0, time.UTC),
			Type:  EventToolResult,
			Payload: map[string]any{
				"tool_name": "kv",
				"input":     map[string]any{"operation": "set", "key": "k", "value": "v"},
				"result":    map[string]any{"ok": true},
			},
		},
	}

	for _, event := range events {
		if err := writer.Append(event); err != nil {
			t.Fatalf("Append returned error: %v", err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	writer, err = OpenStore(eventsPath)
	if err != nil {
		t.Fatalf("OpenStore returned error on second open: %v", err)
	}

	terminal := Event{
		RunID: runID,
		TS:    time.Date(2026, 3, 5, 22, 0, 3, 0, time.UTC),
		Type:  EventRunFinished,
		Payload: map[string]any{
			"status": "success",
		},
	}

	if err := writer.Append(terminal); err != nil {
		t.Fatalf("Append returned error for terminal event: %v", err)
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("Close returned error after second open: %v", err)
	}

	reader, err := OpenReader(eventsPath)
	if err != nil {
		t.Fatalf("OpenReader returned error: %v", err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Fatalf("Reader close returned error: %v", err)
		}
	}()

	gotTypes := make([]string, 0, 4)
	for {
		event, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Reader.Next returned error: %v", err)
		}
		gotTypes = append(gotTypes, event.Type)
	}

	wantTypes := []string{EventRunStarted, EventModelCalled, EventToolResult, EventRunFinished}
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("unexpected event count: got %d want %d", len(gotTypes), len(wantTypes))
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("unexpected event type at index %d: got %q want %q", i, gotTypes[i], wantTypes[i])
		}
	}

	raw, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatalf("ReadFile returned error: %v", err)
	}

	lines := splitNonEmptyLines(string(raw))
	if len(lines) != len(wantTypes) {
		t.Fatalf("unexpected line count: got %d want %d", len(lines), len(wantTypes))
	}

	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line %d is not valid JSON object: %v", i, err)
		}

		for _, key := range []string{"run_id", "ts", "type", "payload"} {
			if _, ok := obj[key]; !ok {
				t.Fatalf("line %d missing key %q", i, key)
			}
		}
	}
}

func TestTraceStoreRejectsInvalidEvent(t *testing.T) {
	writer, err := OpenStore(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatalf("OpenStore returned error: %v", err)
	}
	defer func() {
		if err := writer.Close(); err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	}()

	if err := writer.Append(Event{Type: EventRunStarted}); err == nil {
		t.Fatal("expected append to reject empty run id")
	}

	if err := writer.Append(Event{RunID: "run-1"}); err == nil {
		t.Fatal("expected append to reject empty event type")
	}
}

func TestLargeTraceEvent(t *testing.T) {
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")

	writer, err := OpenStore(eventsPath)
	if err != nil {
		t.Fatalf("OpenStore returned error: %v", err)
	}

	runID := "run-large-trace"
	largeModelText := strings.Repeat("m", 2*1024*1024)
	largeToolOutput := strings.Repeat("t", 3*1024*1024)

	events := []Event{
		{
			RunID: runID,
			TS:    time.Date(2026, 3, 5, 22, 10, 0, 0, time.UTC),
			Type:  EventModelCalled,
			Payload: map[string]any{
				"messages": []map[string]any{{"role": "assistant", "content": largeModelText}},
			},
		},
		{
			RunID: runID,
			TS:    time.Date(2026, 3, 5, 22, 10, 1, 0, time.UTC),
			Type:  EventToolResult,
			Payload: map[string]any{
				"tool_name": "fs.read",
				"result":    map[string]any{"content": largeToolOutput},
			},
		},
	}

	for _, event := range events {
		if err := writer.Append(event); err != nil {
			t.Fatalf("Append returned error: %v", err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	gotEvents, err := ReadAll(eventsPath)
	if err != nil {
		t.Fatalf("ReadAll returned error: %v", err)
	}

	if len(gotEvents) != 2 {
		t.Fatalf("unexpected event count: got %d want %d", len(gotEvents), 2)
	}

	if gotEvents[0].Type != EventModelCalled {
		t.Fatalf("unexpected first event type: got %q want %q", gotEvents[0].Type, EventModelCalled)
	}
	if gotEvents[1].Type != EventToolResult {
		t.Fatalf("unexpected second event type: got %q want %q", gotEvents[1].Type, EventToolResult)
	}

	messages, ok := gotEvents[0].Payload["messages"].([]any)
	if !ok || len(messages) != 1 {
		t.Fatalf("unexpected messages payload shape: %#v", gotEvents[0].Payload["messages"])
	}
	message, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("unexpected message payload shape: %#v", messages[0])
	}
	modelText, ok := message["content"].(string)
	if !ok {
		t.Fatalf("unexpected message content type: %#v", message["content"])
	}
	if len(modelText) != len(largeModelText) {
		t.Fatalf("unexpected model payload length: got %d want %d", len(modelText), len(largeModelText))
	}

	result, ok := gotEvents[1].Payload["result"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected tool result payload shape: %#v", gotEvents[1].Payload["result"])
	}
	toolContent, ok := result["content"].(string)
	if !ok {
		t.Fatalf("unexpected tool content payload type: %#v", result["content"])
	}
	if len(toolContent) != len(largeToolOutput) {
		t.Fatalf("unexpected tool payload length: got %d want %d", len(toolContent), len(largeToolOutput))
	}
}

func splitNonEmptyLines(raw string) []string {
	lines := make([]string, 0)
	start := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\n' {
			continue
		}
		if i > start {
			lines = append(lines, raw[start:i])
		}
		start = i + 1
	}

	if start < len(raw) {
		lines = append(lines, raw[start:])
	}

	return lines
}
