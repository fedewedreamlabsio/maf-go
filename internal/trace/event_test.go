package trace

import "testing"

func TestNewEventInitializesPayload(t *testing.T) {
	e := NewEvent("run-1", EventRunStarted, nil)
	if e.RunID != "run-1" {
		t.Fatalf("unexpected run id: %s", e.RunID)
	}
	if e.Payload == nil {
		t.Fatal("expected payload map to be initialized")
	}
}
