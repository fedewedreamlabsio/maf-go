package trace

import "time"

const (
	EventRunStarted  = "run_started"
	EventModelCalled = "model_called"
	EventToolCalled  = "tool_called"
	EventToolResult  = "tool_result"
	EventRunFinished = "run_finished"
	EventError       = "error"
)

type Event struct {
	RunID   string         `json:"run_id"`
	TS      time.Time      `json:"ts"`
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

func NewEvent(runID, typ string, payload map[string]any) Event {
	if payload == nil {
		payload = map[string]any{}
	}

	return Event{
		RunID:   runID,
		TS:      time.Now().UTC(),
		Type:    typ,
		Payload: payload,
	}
}
