package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func executeReplay(args []string, stdout io.Writer, deps runDeps) error {
	lookup, showedHelp, err := parseRunLookupFlags("replay", args, stdout)
	if err != nil {
		return err
	}
	if showedHelp {
		return nil
	}

	if deps.lookupRun == nil {
		deps.lookupRun = store.LoadRunArtifacts
	}

	artifacts, err := deps.lookupRun("", lookup)
	if err != nil {
		return fmt.Errorf("replay failed for run_id %q: %w", lookup, err)
	}

	output, err := buildReplayOutput(artifacts)
	if err != nil {
		return fmt.Errorf("replay failed for run_id %q: %w", lookup, err)
	}

	raw, err := json.MarshalIndent(output, "", "  ")
	if err != nil {
		return fmt.Errorf("replay failed for run_id %q: encode output: %w", lookup, err)
	}

	_, _ = fmt.Fprintln(stdout, string(raw))

	if !strings.EqualFold(strings.TrimSpace(output.Terminal.Status), "success") {
		return fmt.Errorf("replayed terminal status is %q", strings.TrimSpace(output.Terminal.Status))
	}

	return nil
}

func executeTrace(args []string, stdout io.Writer, deps runDeps) error {
	lookup, showedHelp, err := parseRunLookupFlags("trace", args, stdout)
	if err != nil {
		return err
	}
	if showedHelp {
		return nil
	}

	if deps.lookupRun == nil {
		deps.lookupRun = store.LoadRunArtifacts
	}

	artifacts, err := deps.lookupRun("", lookup)
	if err != nil {
		return fmt.Errorf("trace failed for run_id %q: %w", lookup, err)
	}

	timeline := renderTraceTimeline(lookup, artifacts)
	_, _ = fmt.Fprint(stdout, timeline)
	return nil
}

func renderTraceTimeline(lookup string, artifacts store.RunArtifacts) string {
	runID := strings.TrimSpace(lookup)
	if resolved := replayRunID(artifacts); strings.TrimSpace(resolved) != "" {
		runID = strings.TrimSpace(resolved)
	}

	totalEvents := len(artifacts.Events)
	indexWidth := len(strconv.Itoa(totalEvents))
	if indexWidth < 2 {
		indexWidth = 2
	}

	buffer := &bytes.Buffer{}
	_, _ = fmt.Fprintf(buffer, "Trace timeline for run_id %s\n", runID)
	_, _ = fmt.Fprintf(buffer, "Run artifacts: %s\n", strings.TrimSpace(artifacts.Paths.RunDir))
	_, _ = fmt.Fprintln(buffer, "")

	for i, event := range artifacts.Events {
		details := formatTraceEventDetails(event)
		timestamp := event.TS.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
		_, _ = fmt.Fprintf(buffer, "[%0*d] %s %s", indexWidth, i+1, timestamp, strings.TrimSpace(event.Type))
		if details != "" {
			_, _ = fmt.Fprintf(buffer, " %s", details)
		}
		_, _ = fmt.Fprintln(buffer)
	}

	return buffer.String()
}

func formatTraceEventDetails(event trace.Event) string {
	payload := event.Payload
	details := make([]string, 0, 8)

	if step, ok := payloadInt(payload, "step"); ok {
		details = append(details, fmt.Sprintf("step=%d", step))
	}

	switch strings.TrimSpace(event.Type) {
	case trace.EventRunStarted:
		if input := payloadString(payload, "input"); input != "" {
			details = append(details, fmt.Sprintf("input=%s", strconv.Quote(input)))
		}
	case trace.EventModelCalled:
		if count, ok := payloadInt(payload, "message_count"); ok {
			details = append(details, fmt.Sprintf("message_count=%d", count))
		}
	case trace.EventToolCalled:
		if tool := payloadString(payload, "tool_name"); tool != "" {
			details = append(details, fmt.Sprintf("tool=%s", tool))
		}
		if callID := payloadString(payload, "call_id"); callID != "" {
			details = append(details, fmt.Sprintf("call_id=%s", callID))
		}
		if input := payloadMap(payload, "input"); len(input) > 0 {
			details = append(details, fmt.Sprintf("input=%s", compactJSON(input)))
		}
	case trace.EventToolResult:
		if tool := payloadString(payload, "tool_name"); tool != "" {
			details = append(details, fmt.Sprintf("tool=%s", tool))
		}
		if callID := payloadString(payload, "call_id"); callID != "" {
			details = append(details, fmt.Sprintf("call_id=%s", callID))
		}
		if status := payloadString(payload, "status"); status != "" {
			details = append(details, fmt.Sprintf("status=%s", status))
		}
		if output := payloadMap(payload, "output"); len(output) > 0 {
			details = append(details, fmt.Sprintf("output=%s", compactJSON(output)))
		}
		if failure := payloadMap(payload, "failure"); len(failure) > 0 {
			if classification := payloadString(failure, "classification"); classification != "" {
				details = append(details, fmt.Sprintf("failure.classification=%s", classification))
			}
			if message := payloadString(failure, "message"); message != "" {
				details = append(details, fmt.Sprintf("failure.message=%s", strconv.Quote(message)))
			}
		}
	case trace.EventRunFinished:
		if status := payloadString(payload, "status"); status != "" {
			details = append(details, fmt.Sprintf("status=%s", status))
		}
		if reason := payloadString(payload, "reason"); reason != "" {
			details = append(details, fmt.Sprintf("reason=%s", reason))
		}
		if output := payloadString(payload, "final_output"); output != "" {
			details = append(details, fmt.Sprintf("final_output=%s", strconv.Quote(output)))
		}
		if tokens, ok := payloadInt(payload, "tokens_used"); ok {
			details = append(details, fmt.Sprintf("tokens_used=%d", tokens))
		}
	case trace.EventError:
		if classification := payloadString(payload, "classification"); classification != "" {
			details = append(details, fmt.Sprintf("classification=%s", classification))
		}
		if code := payloadString(payload, "code"); code != "" {
			details = append(details, fmt.Sprintf("code=%s", code))
		}
		if tool := payloadString(payload, "tool_name"); tool != "" {
			details = append(details, fmt.Sprintf("tool=%s", tool))
		}
		if callID := payloadString(payload, "call_id"); callID != "" {
			details = append(details, fmt.Sprintf("call_id=%s", callID))
		}
		if message := payloadString(payload, "message"); message != "" {
			details = append(details, fmt.Sprintf("message=%s", strconv.Quote(message)))
		}
		details = append(details, formatSupplementalPayloadDetails(payload, map[string]struct{}{
			"step":           {},
			"classification": {},
			"code":           {},
			"tool_name":      {},
			"call_id":        {},
			"message":        {},
		})...)
	default:
		if len(payload) > 0 {
			details = append(details, fmt.Sprintf("payload=%s", compactJSON(payload)))
		}
	}

	return strings.Join(details, " ")
}

func payloadInt(payload map[string]any, key string) (int, bool) {
	if payload == nil {
		return 0, false
	}

	raw, ok := payload[key]
	if !ok {
		return 0, false
	}

	switch value := raw.(type) {
	case int:
		return value, true
	case int8:
		return int(value), true
	case int16:
		return int(value), true
	case int32:
		return int(value), true
	case int64:
		return int(value), true
	case uint:
		return int(value), true
	case uint8:
		return int(value), true
	case uint16:
		return int(value), true
	case uint32:
		return int(value), true
	case uint64:
		return int(value), true
	case float32:
		return int(value), true
	case float64:
		return int(value), true
	default:
		return 0, false
	}
}

func payloadMap(payload map[string]any, key string) map[string]any {
	if payload == nil {
		return nil
	}

	raw, ok := payload[key]
	if !ok {
		return nil
	}

	value, ok := raw.(map[string]any)
	if !ok {
		return nil
	}

	return value
}

func compactJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}

	return string(raw)
}

func formatSupplementalPayloadDetails(payload map[string]any, skip map[string]struct{}) []string {
	if len(payload) == 0 {
		return nil
	}

	keys := make([]string, 0, len(payload))
	for key := range payload {
		if _, skipped := skip[key]; skipped {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)

	details := make([]string, 0, len(keys))
	for _, key := range keys {
		if rendered, ok := renderTraceDetailValue(payload[key]); ok {
			details = append(details, fmt.Sprintf("%s=%s", key, rendered))
		}
	}

	return details
}

func renderTraceDetailValue(value any) (string, bool) {
	switch typed := value.(type) {
	case nil:
		return "", false
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return "", false
		}
		if strings.ContainsAny(trimmed, " \t\n\r\"") {
			return strconv.Quote(trimmed), true
		}
		return trimmed, true
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
}

func parseRunLookupFlags(command string, args []string, stdout io.Writer) (string, bool, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	var runID string
	var showHelp bool

	flags.StringVar(&runID, "run-id", "", "Required run identifier")
	flags.BoolVar(&showHelp, "help", false, "Show usage")
	flags.BoolVar(&showHelp, "h", false, "Show usage")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printLookupUsage(stdout, command)
			return "", true, nil
		}
		return "", false, fmt.Errorf("invalid %s flags: %w", command, err)
	}

	if showHelp {
		printLookupUsage(stdout, command)
		return "", true, nil
	}

	if len(flags.Args()) > 0 {
		return "", false, fmt.Errorf("unexpected positional arguments for %s: %s", command, strings.Join(flags.Args(), " "))
	}

	runID = strings.TrimSpace(runID)
	if runID == "" {
		return "", false, fmt.Errorf("missing required --run-id value")
	}

	return runID, false, nil
}

func printLookupUsage(out io.Writer, command string) {
	_, _ = fmt.Fprintf(out, "Usage: maf %s --run-id <id>\n", command)
	_, _ = fmt.Fprintln(out, "")
	_, _ = fmt.Fprintln(out, "Flags:")
	_, _ = fmt.Fprintln(out, "  --run-id <id>  Required run identifier")
}

type replayOutputPayload struct {
	RunID       string                `json:"run_id"`
	Terminal    replayTerminalPayload `json:"terminal"`
	FinalOutput string                `json:"final_output"`
	State       runtime.State         `json:"state"`
}

type replayTerminalPayload struct {
	EventType      string `json:"event_type"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	Classification string `json:"classification,omitempty"`
	Message        string `json:"message,omitempty"`
	finalOutput    string
}

func buildReplayOutput(artifacts store.RunArtifacts) (replayOutputPayload, error) {
	terminal, err := deriveReplayTerminal(artifacts.Events)
	if err != nil {
		return replayOutputPayload{}, err
	}

	terminalStatus := strings.TrimSpace(terminal.Status)
	finalOutput := strings.TrimSpace(terminal.finalOutput)
	if finalOutput == "" && strings.EqualFold(terminalStatus, "success") {
		finalOutput = replayAssistantText(artifacts.State)
	}

	if strings.EqualFold(terminalStatus, "success") && finalOutput == "" {
		return replayOutputPayload{}, fmt.Errorf("missing replay final output in terminal payload and state")
	}

	runID := replayRunID(artifacts)
	if runID == "" {
		return replayOutputPayload{}, fmt.Errorf("missing replay run_id")
	}

	return replayOutputPayload{
		RunID:       runID,
		Terminal:    terminal,
		FinalOutput: finalOutput,
		State:       artifacts.State,
	}, nil
}

func deriveReplayTerminal(events []trace.Event) (replayTerminalPayload, error) {
	if len(events) == 0 {
		return replayTerminalPayload{}, fmt.Errorf("missing replay events")
	}

	hasRunStarted := false
	pendingToolCalls := map[string]struct{}{}
	terminalIndex := -1

	for i, event := range events {
		eventType := strings.TrimSpace(event.Type)

		switch eventType {
		case trace.EventRunStarted:
			hasRunStarted = true
		case trace.EventToolCalled:
			callID := strings.TrimSpace(payloadString(event.Payload, "call_id"))
			if callID == "" {
				return replayTerminalPayload{}, fmt.Errorf("tool_called event at index %d is missing call_id", i)
			}
			pendingToolCalls[callID] = struct{}{}
		case trace.EventToolResult:
			callID := strings.TrimSpace(payloadString(event.Payload, "call_id"))
			if callID == "" {
				return replayTerminalPayload{}, fmt.Errorf("tool_result event at index %d is missing call_id", i)
			}
			if _, exists := pendingToolCalls[callID]; !exists {
				return replayTerminalPayload{}, fmt.Errorf("tool_result event at index %d has no matching tool_called for call_id %q", i, callID)
			}
			delete(pendingToolCalls, callID)

			if i == len(events)-1 && strings.EqualFold(strings.TrimSpace(payloadString(event.Payload, "status")), "failure") {
				terminalIndex = i
			}
		case trace.EventRunFinished, trace.EventError:
			if i != len(events)-1 {
				return replayTerminalPayload{}, fmt.Errorf("terminal event %q at index %d must be the final event", eventType, i)
			}
			terminalIndex = i
		}
	}

	if !hasRunStarted {
		return replayTerminalPayload{}, fmt.Errorf("missing run_started event in replay trace")
	}

	if terminalIndex < 0 {
		return replayTerminalPayload{}, fmt.Errorf("missing terminal event in replay trace")
	}

	if len(pendingToolCalls) > 0 {
		pending := make([]string, 0, len(pendingToolCalls))
		for callID := range pendingToolCalls {
			pending = append(pending, callID)
		}
		sort.Strings(pending)
		return replayTerminalPayload{}, fmt.Errorf("missing tool_result for call_id(s): %s", strings.Join(pending, ", "))
	}

	terminal := events[terminalIndex]
	status := strings.TrimSpace(payloadString(terminal.Payload, "status"))
	classification := strings.TrimSpace(payloadString(terminal.Payload, "classification"))
	message := strings.TrimSpace(payloadString(terminal.Payload, "message"))

	if terminal.Type == trace.EventError && status == "" {
		status = "error"
	}

	if terminal.Type == trace.EventToolResult {
		failure := payloadMap(terminal.Payload, "failure")
		if strings.EqualFold(status, "") {
			status = strings.TrimSpace(payloadString(terminal.Payload, "status"))
		}
		if classification == "" {
			classification = strings.TrimSpace(payloadString(failure, "classification"))
		}
		if message == "" {
			message = strings.TrimSpace(payloadString(failure, "message"))
		}
	}

	return replayTerminalPayload{
		EventType:      strings.TrimSpace(terminal.Type),
		Status:         status,
		Reason:         strings.TrimSpace(payloadString(terminal.Payload, "reason")),
		Classification: classification,
		Message:        message,
		finalOutput:    strings.TrimSpace(payloadString(terminal.Payload, "final_output")),
	}, nil
}

func replayRunID(artifacts store.RunArtifacts) string {
	for _, event := range artifacts.Events {
		if runID := strings.TrimSpace(event.RunID); runID != "" {
			return runID
		}
	}

	if raw, ok := artifacts.Metadata["run_id"]; ok {
		if runID, ok := raw.(string); ok {
			return strings.TrimSpace(runID)
		}
	}

	return ""
}

func replayAssistantText(state runtime.State) string {
	for i := len(state.Messages) - 1; i >= 0; i-- {
		message := state.Messages[i]
		if strings.EqualFold(strings.TrimSpace(message.Role), "assistant") {
			if content := strings.TrimSpace(message.Content); content != "" {
				return content
			}
		}
	}

	return ""
}
