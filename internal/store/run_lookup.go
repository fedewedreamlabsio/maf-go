package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

var ErrInvalidRunID = errors.New("invalid run_id")
var ErrRunNotFound = errors.New("run artifacts not found")
var ErrCorruptArtifacts = errors.New("run artifacts are corrupt")

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type RunArtifacts struct {
	Paths    Paths
	Events   []trace.Event
	State    runtime.State
	Metadata map[string]any
}

func LoadRunArtifacts(rootDir, runID string) (RunArtifacts, error) {
	normalizedRunID, err := sanitizeRunID(runID)
	if err != nil {
		return RunArtifacts{}, err
	}

	paths := RunPaths(rootDir, normalizedRunID)
	if err := ensureRunDirWithinRoot(paths.RootDir, paths.RunDir); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: run_id %q escapes runs root", ErrInvalidRunID, normalizedRunID)
	}

	for _, path := range []string{paths.EventsJSONL, paths.StateJSON, paths.MetadataJSON} {
		if err := requireArtifactFile(path, normalizedRunID, paths.RootDir); err != nil {
			return RunArtifacts{}, err
		}
	}

	events, err := trace.ReadAll(paths.EventsJSONL)
	if err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is unreadable/corrupt: %v", ErrCorruptArtifacts, paths.EventsJSONL, err)
	}
	if len(events) == 0 {
		return RunArtifacts{}, fmt.Errorf("%w: %s has no events", ErrCorruptArtifacts, paths.EventsJSONL)
	}
	if err := validateEventsRunID(events, normalizedRunID); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is semantically invalid: %v", ErrCorruptArtifacts, paths.EventsJSONL, err)
	}

	stateRaw, stateDoc, err := readJSONObject(paths.StateJSON)
	if err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is unreadable/corrupt: %v", ErrCorruptArtifacts, paths.StateJSON, err)
	}

	if err := validateStateShape(stateDoc); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is semantically invalid: %v", ErrCorruptArtifacts, paths.StateJSON, err)
	}

	state := runtime.State{}
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is unreadable/corrupt: %v", ErrCorruptArtifacts, paths.StateJSON, err)
	}
	if err := validateStateMessages(state); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is semantically invalid: %v", ErrCorruptArtifacts, paths.StateJSON, err)
	}

	_, metadata, err := readJSONObject(paths.MetadataJSON)
	if err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is unreadable/corrupt: %v", ErrCorruptArtifacts, paths.MetadataJSON, err)
	}

	if err := validateMetadataShape(metadata, normalizedRunID); err != nil {
		return RunArtifacts{}, fmt.Errorf("%w: %s is semantically invalid: %v", ErrCorruptArtifacts, paths.MetadataJSON, err)
	}

	return RunArtifacts{
		Paths:    paths,
		Events:   events,
		State:    state,
		Metadata: metadata,
	}, nil
}

func sanitizeRunID(runID string) (string, error) {
	normalized := strings.TrimSpace(runID)
	if normalized == "" {
		return "", fmt.Errorf("%w: run_id is required", ErrInvalidRunID)
	}

	if !runIDPattern.MatchString(normalized) {
		return "", fmt.Errorf("%w: run_id %q must match %s", ErrInvalidRunID, runID, runIDPattern.String())
	}

	if strings.ContainsRune(normalized, os.PathSeparator) || strings.Contains(normalized, "/") || strings.Contains(normalized, `\`) {
		return "", fmt.Errorf("%w: run_id %q cannot contain path separators", ErrInvalidRunID, runID)
	}

	return normalized, nil
}

func ensureRunDirWithinRoot(rootDir, runDir string) error {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return err
	}

	absRunDir, err := filepath.Abs(runDir)
	if err != nil {
		return err
	}

	rel, err := filepath.Rel(absRoot, absRunDir)
	if err != nil {
		return err
	}

	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("resolved path %q is outside root %q", absRunDir, absRoot)
	}

	return nil
}

func requireArtifactFile(path, runID, rootDir string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: run_id %q does not exist under %q (missing %s)", ErrRunNotFound, runID, rootDir, filepath.Base(path))
		}
		return fmt.Errorf("%w: cannot access %s: %v", ErrCorruptArtifacts, path, err)
	}

	if info.IsDir() {
		return fmt.Errorf("%w: expected file but found directory at %s", ErrCorruptArtifacts, path)
	}

	return nil
}

func readJSONObject(path string) ([]byte, map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}

	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil, fmt.Errorf("empty file")
	}

	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, nil, err
	}

	if decoded == nil {
		return nil, nil, fmt.Errorf("expected top-level JSON object")
	}

	return raw, decoded, nil
}

func validateEventsRunID(events []trace.Event, expectedRunID string) error {
	for i, event := range events {
		runID := strings.TrimSpace(event.RunID)
		if runID == "" {
			return fmt.Errorf("event[%d] is missing run_id", i)
		}
		if runID != expectedRunID {
			return fmt.Errorf("event[%d] run_id %q does not match requested run_id %q", i, runID, expectedRunID)
		}
	}

	return nil
}

func validateStateShape(stateDoc map[string]any) error {
	rawMessages, ok := stateDoc["messages"]
	if !ok {
		return fmt.Errorf("missing required field \"messages\"")
	}

	messages, ok := rawMessages.([]any)
	if !ok {
		return fmt.Errorf("field \"messages\" must be an array")
	}

	if len(messages) == 0 {
		return fmt.Errorf("field \"messages\" must include at least one message")
	}

	for i, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("messages[%d] must be an object", i)
		}

		if strings.TrimSpace(stringField(message, "role")) == "" {
			return fmt.Errorf("messages[%d].role is required", i)
		}

		if strings.TrimSpace(stringField(message, "content")) == "" {
			return fmt.Errorf("messages[%d].content is required", i)
		}
	}

	return nil
}

func validateStateMessages(state runtime.State) error {
	if len(state.Messages) == 0 {
		return fmt.Errorf("messages must include at least one item")
	}

	for i, message := range state.Messages {
		if strings.TrimSpace(message.Role) == "" {
			return fmt.Errorf("messages[%d].role is required", i)
		}
		if strings.TrimSpace(message.Content) == "" {
			return fmt.Errorf("messages[%d].content is required", i)
		}
	}

	return nil
}

func validateMetadataShape(metadata map[string]any, expectedRunID string) error {
	runID := strings.TrimSpace(stringField(metadata, "run_id"))
	if runID == "" {
		return fmt.Errorf("missing required field \"run_id\"")
	}
	if runID != expectedRunID {
		return fmt.Errorf("metadata run_id %q does not match requested run_id %q", runID, expectedRunID)
	}

	artifactDir := strings.TrimSpace(stringField(metadata, "artifact_dir"))
	if artifactDir == "" {
		return fmt.Errorf("missing required field \"artifact_dir\"")
	}
	if filepath.Base(filepath.Clean(artifactDir)) != expectedRunID {
		return fmt.Errorf("metadata artifact_dir %q does not match requested run_id %q", artifactDir, expectedRunID)
	}

	adapter := objectField(metadata, "adapter")
	if adapter == nil {
		return fmt.Errorf("missing required object \"adapter\"")
	}
	if strings.TrimSpace(stringField(adapter, "provider")) == "" {
		return fmt.Errorf("adapter.provider is required")
	}

	runtimeControls := objectField(metadata, "runtime_controls")
	if runtimeControls == nil {
		return fmt.Errorf("missing required object \"runtime_controls\"")
	}

	rawAllowlist, ok := runtimeControls["tool_allowlist"]
	if !ok {
		return fmt.Errorf("runtime_controls.tool_allowlist is required")
	}
	if _, ok := rawAllowlist.([]any); !ok {
		return fmt.Errorf("runtime_controls.tool_allowlist must be an array")
	}

	if objectField(runtimeControls, "budgets") == nil {
		return fmt.Errorf("runtime_controls.budgets is required")
	}

	return nil
}

func objectField(input map[string]any, key string) map[string]any {
	raw, ok := input[key]
	if !ok {
		return nil
	}

	object, ok := raw.(map[string]any)
	if !ok {
		return nil
	}

	return object
}

func stringField(input map[string]any, key string) string {
	raw, ok := input[key]
	if !ok {
		return ""
	}

	value, ok := raw.(string)
	if !ok {
		return ""
	}

	return value
}
