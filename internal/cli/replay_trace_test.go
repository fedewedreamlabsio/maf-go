package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestReplayAndTraceUnknownRunIDFailCleanly(t *testing.T) {
	for _, command := range []string{"replay", "trace"} {
		t.Run(command, func(t *testing.T) {
			code, _, stderr := commandExitCode([]string{command, "--run-id", "run-does-not-exist"}, runDeps{})
			if code == 0 {
				t.Fatalf("expected non-zero exit code for unknown run_id, stderr=%q", stderr)
			}
			if !strings.Contains(stderr, "run_id") {
				t.Fatalf("expected actionable run_id error, got %q", stderr)
			}
		})
	}
}

func TestReplayAndTraceCorruptArtifactsFailCleanly(t *testing.T) {
	runID := "run-corrupt-cli"
	wd := t.TempDir()
	paths := store.RunPaths(filepath.Join(wd, store.DefaultRunsRoot), runID)

	if err := os.MkdirAll(paths.RunDir, 0o755); err != nil {
		t.Fatalf("mkdir run dir: %v", err)
	}
	if err := os.WriteFile(paths.EventsJSONL, []byte("{not-json}\n"), 0o644); err != nil {
		t.Fatalf("write corrupt events: %v", err)
	}

	stateRaw, err := json.Marshal(map[string]any{"messages": []any{}})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(paths.StateJSON, append(stateRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	metadataRaw, err := json.Marshal(map[string]any{"run_id": runID})
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	if err := os.WriteFile(paths.MetadataJSON, append(metadataRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write metadata: %v", err)
	}

	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(wd); err != nil {
		t.Fatalf("chdir to temp dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(originalWD)
	})

	for _, command := range []string{"replay", "trace"} {
		t.Run(command, func(t *testing.T) {
			code, _, stderr := commandExitCode([]string{command, "--run-id", runID}, runDeps{})
			if code == 0 {
				t.Fatalf("expected non-zero exit code for corrupt artifacts, stderr=%q", stderr)
			}
			if !strings.Contains(strings.ToLower(stderr), "corrupt") {
				t.Fatalf("expected corrupt-artifacts message, got %q", stderr)
			}
		})
	}
}

func TestReplayAndTraceMismatchedRunIDArtifactsFailCleanly(t *testing.T) {
	wd := t.TempDir()
	sourceRunID := "run-source-cli"
	targetRunID := "run-target-cli"

	sourcePaths := writeReplayArtifacts(t, wd, sourceRunID, replayFixture{
		finalOutput: "copied artifact payload",
		toolInput:   map[string]any{"operation": "get", "key": "x"},
		toolOutput:  map[string]any{"found": false, "value": ""},
	})

	targetPaths := store.RunPaths(filepath.Join(wd, store.DefaultRunsRoot), targetRunID)
	if err := os.MkdirAll(targetPaths.RunDir, 0o755); err != nil {
		t.Fatalf("mkdir target run dir: %v", err)
	}

	for source, target := range map[string]string{
		sourcePaths.EventsJSONL:  targetPaths.EventsJSONL,
		sourcePaths.StateJSON:    targetPaths.StateJSON,
		sourcePaths.MetadataJSON: targetPaths.MetadataJSON,
	} {
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatalf("read source artifact %s: %v", source, err)
		}
		if err := os.WriteFile(target, raw, 0o644); err != nil {
			t.Fatalf("write copied artifact %s: %v", target, err)
		}
	}

	withWorkingDir(t, wd)

	for _, command := range []string{"replay", "trace"} {
		t.Run(command, func(t *testing.T) {
			code, _, stderr := commandExitCode([]string{command, "--run-id", targetRunID}, runDeps{})
			if code == 0 {
				t.Fatalf("expected non-zero exit code for mismatched run_id artifacts, stderr=%q", stderr)
			}
			if !strings.Contains(strings.ToLower(stderr), "corrupt") {
				t.Fatalf("expected corrupt-artifacts message, got %q", stderr)
			}
			if !strings.Contains(strings.ToLower(stderr), "run_id") {
				t.Fatalf("expected run_id mismatch detail, got %q", stderr)
			}
		})
	}
}

func TestReplayOffline(t *testing.T) {
	runID := "run-replay-offline"
	wd := t.TempDir()
	sentinelPath := filepath.Join(wd, "sentinel-side-effect.txt")

	writeReplayArtifacts(t, wd, runID, replayFixture{
		finalOutput: "offline replay result",
		toolInput: map[string]any{
			"command": "sh",
			"args":    []any{"-c", "echo replay-should-not-run > " + sentinelPath},
		},
		toolOutput: map[string]any{
			"stdout": "recorded only",
			"stderr": "",
			"exit":   float64(0),
		},
	})

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if code != 0 {
		t.Fatalf("expected replay to succeed offline, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if _, err := os.Stat(sentinelPath); !os.IsNotExist(err) {
		t.Fatalf("expected replay to avoid live side effects, sentinel path stat err=%v", err)
	}

	if !strings.Contains(stdout, "offline replay result") {
		t.Fatalf("expected replay output to include recorded final output, got %q", stdout)
	}
}

func TestReplayMatchesOutput(t *testing.T) {
	runID := "run-replay-matches"
	wd := t.TempDir()

	expectedState := runtime.State{
		Messages: []runtime.Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "replayed final answer"},
		},
		Vars: map[string]string{"mode": "replay"},
	}

	writeReplayArtifacts(t, wd, runID, replayFixture{
		finalOutput: "replayed final answer",
		state:       expectedState,
		toolInput: map[string]any{
			"operation": "set",
			"key":       "x",
			"value":     "1",
		},
		toolOutput: map[string]any{
			"operation": "set",
			"key":       "x",
			"value":     "1",
		},
	})

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if code != 0 {
		t.Fatalf("expected replay success, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	var got replayOutput
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode replay output JSON: %v (stdout=%q)", err, stdout)
	}

	if got.RunID != runID {
		t.Fatalf("unexpected replay run_id: got %q want %q", got.RunID, runID)
	}

	if got.Terminal.EventType != trace.EventRunFinished || got.Terminal.Status != "success" {
		t.Fatalf("unexpected terminal replay output: %#v", got.Terminal)
	}

	if got.FinalOutput != "replayed final answer" {
		t.Fatalf("unexpected replay final_output: %q", got.FinalOutput)
	}

	if !reflect.DeepEqual(got.State, expectedState) {
		t.Fatalf("unexpected replay state: got %#v want %#v", got.State, expectedState)
	}
}

func TestReplayDoesNotMutateSourceArtifacts(t *testing.T) {
	runID := "run-replay-no-mutation"
	wd := t.TempDir()

	paths := writeReplayArtifacts(t, wd, runID, replayFixture{
		finalOutput: "immutable artifacts",
		toolInput:   map[string]any{"operation": "get", "key": "foo"},
		toolOutput:  map[string]any{"found": false, "value": ""},
	})

	before := map[string][]byte{}
	for _, path := range []string{paths.EventsJSONL, paths.StateJSON, paths.MetadataJSON} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read artifact before replay (%s): %v", path, err)
		}
		before[path] = raw
	}

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if code != 0 {
		t.Fatalf("expected replay success, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, path := range []string{paths.EventsJSONL, paths.StateJSON, paths.MetadataJSON} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read artifact after replay (%s): %v", path, err)
		}

		if !bytes.Equal(raw, before[path]) {
			t.Fatalf("expected replay to leave artifact unchanged: %s", path)
		}
	}
}

func TestTraceCommand(t *testing.T) {
	runID := "run-trace-command"
	wd := t.TempDir()

	writeReplayArtifacts(t, wd, runID, replayFixture{
		finalOutput: "trace final answer",
		toolInput: map[string]any{
			"operation": "set",
			"key":       "trace-key",
			"value":     "trace-value",
		},
		toolOutput: map[string]any{
			"operation": "set",
			"key":       "trace-key",
			"value":     "trace-value",
		},
	})

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"trace", "--run-id", runID}, runDeps{})
	if code != 0 {
		t.Fatalf("expected trace command to succeed, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, fragment := range []string{
		"Trace timeline for run_id run-trace-command",
		"run_started",
		"model_called",
		"tool_called",
		"tool_result",
		"run_finished",
		"step=1",
		"tool=kv",
		"call_id=call_1",
	} {
		if !strings.Contains(stdout, fragment) {
			t.Fatalf("expected trace output to contain %q, got %q", fragment, stdout)
		}
	}

	assertAppearsInOrder(t, stdout, []string{"run_started", "model_called", "tool_called", "tool_result", "run_finished"})
}

func TestTraceRendering(t *testing.T) {
	runID := "run-trace-rendering"
	wd := t.TempDir()

	writeTraceArtifacts(t, wd, runID, []trace.Event{
		trace.NewEvent(runID, trace.EventRunStarted, map[string]any{"input": "trigger timeout"}),
		trace.NewEvent(runID, trace.EventModelCalled, map[string]any{"step": float64(1), "message_count": float64(1)}),
		trace.NewEvent(runID, trace.EventToolCalled, map[string]any{
			"step":      float64(1),
			"call_id":   "call_timeout",
			"tool_name": "shell.exec",
			"input": map[string]any{
				"command": "sleep 5",
			},
		}),
		trace.NewEvent(runID, trace.EventToolResult, map[string]any{
			"step":      float64(1),
			"call_id":   "call_timeout",
			"tool_name": "shell.exec",
			"status":    "failure",
			"failure": map[string]any{
				"classification": "timeout",
				"message":        "command timed out",
			},
		}),
		trace.NewEvent(runID, trace.EventError, map[string]any{
			"step":           float64(1),
			"call_id":        "call_timeout",
			"stage":          "tool_setup",
			"classification": "runtime_error",
			"message":        "tool \"shell.exec\" call \"call_timeout\" failed: command timed out",
		}),
	})

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"trace", "--run-id", runID}, runDeps{})
	if code != 0 {
		t.Fatalf("expected trace command to succeed, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, fragment := range []string{
		"Trace timeline for run_id run-trace-rendering",
		"tool_result",
		"status=failure",
		"failure.classification=timeout",
		"failure.message=\"command timed out\"",
		"error",
		"classification=runtime_error",
		"stage=tool_setup",
		"message=\"tool \\\"shell.exec\\\" call \\\"call_timeout\\\" failed: command timed out\"",
	} {
		if !strings.Contains(stdout, fragment) {
			t.Fatalf("expected trace output to contain %q, got %q", fragment, stdout)
		}
	}

	assertAppearsInOrder(t, stdout, []string{"run_started", "model_called", "tool_called", "tool_result", "error"})
}

func TestRunTraceReplayRoundTrip(t *testing.T) {
	wd := t.TempDir()
	withWorkingDir(t, wd)

	provider := newScriptedResponsesServer(t,
		providerToolCallResponse("resp-success-1", "call_success", "shell.exec", map[string]any{
			"command": "sh",
			"args":    []any{"-c", "printf tool-backed-success"},
		}),
		providerFinalResponse("resp-success-2", "round-trip final output"),
	)

	deps := runDeps{envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"})}

	runCode, runStdout, runStderr := commandExitCode([]string{
		"run",
		"--input", "tool-backed round trip",
		"--base-url", provider.URL + "/v1",
		"--tools", "shell.exec",
	}, deps)
	if runCode != 0 {
		t.Fatalf("expected run command success, code=%d stdout=%q stderr=%q", runCode, runStdout, runStderr)
	}

	runID := parseRunIDFromRunOutput(t, runStdout)
	if !strings.Contains(runStdout, "round-trip final output") {
		t.Fatalf("expected run stdout to include final output, got %q", runStdout)
	}

	traceCode, traceStdout, traceStderr := commandExitCode([]string{"trace", "--run-id", runID}, runDeps{})
	if traceCode != 0 {
		t.Fatalf("expected trace command success, code=%d stdout=%q stderr=%q", traceCode, traceStdout, traceStderr)
	}

	for _, fragment := range []string{
		"Trace timeline for run_id " + runID,
		"run_started",
		"model_called",
		"tool_called",
		"tool_result",
		"run_finished",
		"status=success",
		"final_output=\"round-trip final output\"",
	} {
		if !strings.Contains(traceStdout, fragment) {
			t.Fatalf("expected trace output to contain %q, got %q", fragment, traceStdout)
		}
	}

	replayCode, replayStdout, replayStderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if replayCode != 0 {
		t.Fatalf("expected replay command success, code=%d stdout=%q stderr=%q", replayCode, replayStdout, replayStderr)
	}

	var replay replayOutput
	if err := json.Unmarshal([]byte(replayStdout), &replay); err != nil {
		t.Fatalf("decode replay output: %v (stdout=%q)", err, replayStdout)
	}

	if replay.RunID != runID {
		t.Fatalf("expected replay run_id %q, got %q", runID, replay.RunID)
	}
	if replay.Terminal.EventType != trace.EventRunFinished || replay.Terminal.Status != "success" {
		t.Fatalf("unexpected replay terminal payload: %#v", replay.Terminal)
	}
	if replay.FinalOutput != "round-trip final output" {
		t.Fatalf("unexpected replay final output: %q", replay.FinalOutput)
	}
}

func TestTimeoutReplayFlow(t *testing.T) {
	wd := t.TempDir()
	withWorkingDir(t, wd)

	sentinelPath := filepath.Join(wd, "timeout-replay-sentinel.txt")
	commandScript := fmt.Sprintf("echo timeout-side-effect > %q; sleep 5", sentinelPath)

	provider := newScriptedResponsesServer(t,
		providerToolCallResponse("resp-timeout-1", "call_timeout", "shell.exec", map[string]any{
			"command":    "sh",
			"args":       []any{"-c", commandScript},
			"timeout_ms": float64(40),
		}),
	)

	deps := runDeps{envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"})}

	runCode, runStdout, runStderr := commandExitCode([]string{
		"run",
		"--input", "trigger timeout",
		"--base-url", provider.URL + "/v1",
		"--tools", "shell.exec",
	}, deps)
	if runCode == 0 {
		t.Fatalf("expected timeout run to fail, stdout=%q stderr=%q", runStdout, runStderr)
	}

	runID := parseRunIDFromRunOutput(t, runStdout)
	if !strings.Contains(runStderr, "tool \"shell.exec\" call \"call_timeout\" failed") {
		t.Fatalf("expected timeout run stderr to describe failed tool call, got %q", runStderr)
	}

	if _, err := os.Stat(sentinelPath); err != nil {
		t.Fatalf("expected original timeout tool call to create sentinel side effect, stat err=%v", err)
	}
	if err := os.Remove(sentinelPath); err != nil {
		t.Fatalf("remove sentinel before replay: %v", err)
	}

	traceCode, traceStdout, traceStderr := commandExitCode([]string{"trace", "--run-id", runID}, runDeps{})
	if traceCode != 0 {
		t.Fatalf("expected trace command success for timeout run, code=%d stdout=%q stderr=%q", traceCode, traceStdout, traceStderr)
	}

	if !strings.Contains(traceStdout, "failure.classification=timeout") {
		t.Fatalf("expected timeout classification in trace output, got %q", traceStdout)
	}
	if strings.Contains(traceStdout, "classification=runtime_error") {
		t.Fatalf("expected no downgraded runtime_error classification in trace output, got %q", traceStdout)
	}

	replayCode, replayStdout, replayStderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if replayCode == 0 {
		t.Fatalf("expected replay of timeout run to fail, stdout=%q stderr=%q", replayStdout, replayStderr)
	}

	var replay replayOutput
	if err := json.Unmarshal([]byte(replayStdout), &replay); err != nil {
		t.Fatalf("decode replay timeout output: %v (stdout=%q)", err, replayStdout)
	}

	if replay.RunID != runID {
		t.Fatalf("expected replay run_id %q, got %q", runID, replay.RunID)
	}
	if replay.Terminal.Classification != "timeout" {
		t.Fatalf("expected replay timeout classification, got %#v", replay.Terminal)
	}
	if replay.Terminal.Status != "failure" {
		t.Fatalf("expected replay terminal status failure, got %#v", replay.Terminal)
	}

	if _, err := os.Stat(sentinelPath); !os.IsNotExist(err) {
		t.Fatalf("expected replay to avoid re-running timed-out tool side effect, stat err=%v", err)
	}
}

func TestReplayFailureDoesNotUseAssistantFallbackFinalOutput(t *testing.T) {
	runID := "run-replay-failure-no-fallback"
	wd := t.TempDir()

	paths := writeTraceArtifacts(t, wd, runID, []trace.Event{
		trace.NewEvent(runID, trace.EventRunStarted, map[string]any{"input": "trigger timeout"}),
		trace.NewEvent(runID, trace.EventModelCalled, map[string]any{"step": float64(1), "message_count": float64(1)}),
		trace.NewEvent(runID, trace.EventToolCalled, map[string]any{
			"step":      float64(1),
			"call_id":   "call_timeout",
			"tool_name": "shell.exec",
			"input": map[string]any{
				"command": "sleep 5",
			},
		}),
		trace.NewEvent(runID, trace.EventToolResult, map[string]any{
			"step":      float64(1),
			"call_id":   "call_timeout",
			"tool_name": "shell.exec",
			"status":    "failure",
			"failure": map[string]any{
				"classification": "timeout",
				"message":        "command timed out",
			},
		}),
	})

	stateRaw, err := json.Marshal(runtime.State{Messages: []runtime.Message{
		{Role: "user", Content: "trigger timeout"},
		{Role: "assistant", Content: "stale partial assistant text"},
	}})
	if err != nil {
		t.Fatalf("marshal stale state: %v", err)
	}
	if err := os.WriteFile(paths.StateJSON, append(stateRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write stale state: %v", err)
	}

	withWorkingDir(t, wd)

	code, stdout, stderr := commandExitCode([]string{"replay", "--run-id", runID}, runDeps{})
	if code == 0 {
		t.Fatalf("expected replay of failed terminal to return non-zero, stdout=%q stderr=%q", stdout, stderr)
	}

	var replay replayOutput
	if err := json.Unmarshal([]byte(stdout), &replay); err != nil {
		t.Fatalf("decode replay output JSON: %v (stdout=%q)", err, stdout)
	}

	if replay.Terminal.EventType != trace.EventToolResult || replay.Terminal.Status != "failure" {
		t.Fatalf("unexpected terminal replay output: %#v", replay.Terminal)
	}

	if replay.FinalOutput != "" {
		t.Fatalf("expected failed replay final_output to stay empty without terminal payload, got %q", replay.FinalOutput)
	}
}

type replayFixture struct {
	state       runtime.State
	finalOutput string
	toolInput   map[string]any
	toolOutput  map[string]any
}

type replayOutput struct {
	RunID       string         `json:"run_id"`
	Terminal    replayTerminal `json:"terminal"`
	FinalOutput string         `json:"final_output"`
	State       runtime.State  `json:"state"`
}

type replayTerminal struct {
	EventType      string `json:"event_type"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
	Classification string `json:"classification"`
	Message        string `json:"message"`
}

func writeReplayArtifacts(t *testing.T, root, runID string, fixture replayFixture) store.Paths {
	t.Helper()

	paths := store.RunPaths(filepath.Join(root, store.DefaultRunsRoot), runID)
	if err := os.MkdirAll(paths.RunDir, 0o755); err != nil {
		t.Fatalf("mkdir run dir: %v", err)
	}

	storeWriter, err := trace.OpenStore(paths.EventsJSONL)
	if err != nil {
		t.Fatalf("open trace store: %v", err)
	}
	t.Cleanup(func() { _ = storeWriter.Close() })

	if err := storeWriter.Append(trace.NewEvent(runID, trace.EventRunStarted, map[string]any{"input": "hello"})); err != nil {
		t.Fatalf("append run_started: %v", err)
	}
	if err := storeWriter.Append(trace.NewEvent(runID, trace.EventModelCalled, map[string]any{"step": float64(1), "message_count": float64(1)})); err != nil {
		t.Fatalf("append model_called: %v", err)
	}
	if err := storeWriter.Append(trace.NewEvent(runID, trace.EventToolCalled, map[string]any{
		"call_id":   "call_1",
		"tool_name": "kv",
		"input":     fixture.toolInput,
	})); err != nil {
		t.Fatalf("append tool_called: %v", err)
	}
	if err := storeWriter.Append(trace.NewEvent(runID, trace.EventToolResult, map[string]any{
		"call_id":   "call_1",
		"tool_name": "kv",
		"input":     fixture.toolInput,
		"status":    "success",
		"output":    fixture.toolOutput,
	})); err != nil {
		t.Fatalf("append tool_result: %v", err)
	}
	if err := storeWriter.Append(trace.NewEvent(runID, trace.EventRunFinished, map[string]any{
		"status":       "success",
		"step":         float64(2),
		"final_output": fixture.finalOutput,
	})); err != nil {
		t.Fatalf("append run_finished: %v", err)
	}

	if err := storeWriter.Close(); err != nil {
		t.Fatalf("close trace store: %v", err)
	}

	state := fixture.state
	if len(state.Messages) == 0 {
		state = runtime.State{Messages: []runtime.Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: fixture.finalOutput},
		}}
	}

	stateRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(paths.StateJSON, append(stateRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	metadataRaw, err := json.Marshal(map[string]any{
		"run_id":       runID,
		"artifact_dir": paths.RunDir,
		"adapter": map[string]any{
			"provider": "openai_responses",
			"model":    "gpt-5.4",
			"base_url": "http://127.0.0.1:3100/v1",
		},
		"runtime_controls": map[string]any{
			"tool_allowlist": []any{"kv"},
			"budgets": map[string]any{
				"max_steps":  float64(0),
				"max_tokens": float64(0),
				"timeout_ms": float64(0),
			},
		},
		"terminal": map[string]any{
			"event_type": trace.EventRunFinished,
			"status":     "success",
		},
	})
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	if err := os.WriteFile(paths.MetadataJSON, append(metadataRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write metadata: %v", err)
	}

	return paths
}

func withWorkingDir(t *testing.T, dir string) {
	t.Helper()

	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	t.Cleanup(func() {
		_ = os.Chdir(originalWD)
	})
}

func writeTraceArtifacts(t *testing.T, root, runID string, events []trace.Event) store.Paths {
	t.Helper()

	paths := store.RunPaths(filepath.Join(root, store.DefaultRunsRoot), runID)
	if err := os.MkdirAll(paths.RunDir, 0o755); err != nil {
		t.Fatalf("mkdir run dir: %v", err)
	}

	storeWriter, err := trace.OpenStore(paths.EventsJSONL)
	if err != nil {
		t.Fatalf("open trace store: %v", err)
	}

	for _, event := range events {
		if err := storeWriter.Append(event); err != nil {
			t.Fatalf("append trace event: %v", err)
		}
	}

	if err := storeWriter.Close(); err != nil {
		t.Fatalf("close trace store: %v", err)
	}

	stateRaw, err := json.Marshal(runtime.State{Messages: []runtime.Message{{Role: "user", Content: "trace"}}})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(paths.StateJSON, append(stateRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	metadataRaw, err := json.Marshal(map[string]any{
		"run_id":       runID,
		"artifact_dir": paths.RunDir,
		"adapter": map[string]any{
			"provider": "openai_responses",
			"model":    "gpt-5.4",
			"base_url": "http://127.0.0.1:3100/v1",
		},
		"runtime_controls": map[string]any{
			"tool_allowlist": []any{"kv"},
			"budgets": map[string]any{
				"max_steps":  float64(0),
				"max_tokens": float64(0),
				"timeout_ms": float64(0),
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	if err := os.WriteFile(paths.MetadataJSON, append(metadataRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write metadata: %v", err)
	}

	return paths
}

func assertAppearsInOrder(t *testing.T, content string, parts []string) {
	t.Helper()

	position := -1
	for _, part := range parts {
		next := strings.Index(content[position+1:], part)
		if next < 0 {
			t.Fatalf("expected %q in content after index %d; content=%q", part, position, content)
		}
		position += next + 1
	}
}

func parseRunIDFromRunOutput(t *testing.T, stdout string) string {
	t.Helper()

	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "run_id:") {
			continue
		}

		runID := strings.TrimSpace(strings.TrimPrefix(trimmed, "run_id:"))
		if runID != "" {
			return runID
		}
	}

	t.Fatalf("failed to parse run_id from stdout: %q", stdout)
	return ""
}

func newScriptedResponsesServer(t *testing.T, responses ...map[string]any) *httptest.Server {
	t.Helper()

	var callCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Helper()

		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}

		index := int(callCount.Add(1)) - 1
		if index < 0 || index >= len(responses) {
			http.Error(w, "unexpected provider call", http.StatusInternalServerError)
			return
		}

		body, err := json.Marshal(responses[index])
		if err != nil {
			t.Fatalf("marshal scripted provider response: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))

	t.Cleanup(func() {
		server.Close()
		if got, want := int(callCount.Load()), len(responses); got != want {
			t.Fatalf("unexpected provider call count: got %d want %d", got, want)
		}
	})

	return server
}

func providerToolCallResponse(id, callID, toolName string, arguments map[string]any) map[string]any {
	raw, _ := json.Marshal(arguments)

	return map[string]any{
		"id": id,
		"output": []any{
			map[string]any{
				"type":      "function_call",
				"call_id":   callID,
				"name":      toolName,
				"arguments": string(raw),
			},
		},
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
	}
}

func providerFinalResponse(id, text string) map[string]any {
	return map[string]any{
		"id": id,
		"output": []any{
			map[string]any{
				"type": "message",
				"content": []any{
					map[string]any{"type": "output_text", "text": text},
				},
			},
		},
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
	}
}
