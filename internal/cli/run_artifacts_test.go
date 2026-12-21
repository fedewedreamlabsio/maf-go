package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/adapters/openai"
	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestRunArtifacts(t *testing.T) {
	server := newFinalOnlyResponsesServer(t, "artifact test output")
	defer server.Close()

	artifactsRoot := t.TempDir()
	allowlist := []string{"kv", "fs.read"}

	var started runStartedInfo
	result, err := invokeRuntimeRun(context.Background(), runInvocation{
		Input:         "hello",
		AdapterCfg:    openai.Config{APIKey: "sk-test", BaseURL: server.URL, Model: "gpt-artifacts"},
		ToolAllowlist: allowlist,
		ArtifactsRoot: artifactsRoot,
		OnRunStarted: func(info runStartedInfo) {
			started = info
		},
	})
	if err != nil {
		t.Fatalf("invokeRuntimeRun returned error: %v", err)
	}

	if result.FinalOutput != "artifact test output" {
		t.Fatalf("unexpected final output: %q", result.FinalOutput)
	}

	if strings.TrimSpace(started.RunID) == "" {
		t.Fatalf("expected run_id from run_started callback")
	}

	paths := store.RunPaths(artifactsRoot, started.RunID)
	if started.ArtifactDir != paths.RunDir {
		t.Fatalf("unexpected artifact dir from callback: got %q want %q", started.ArtifactDir, paths.RunDir)
	}

	for _, path := range []string{paths.EventsJSONL, paths.StateJSON, paths.MetadataJSON} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected artifact file %q: %v", path, err)
		}
	}

	events, err := trace.ReadAll(paths.EventsJSONL)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if len(events) < 2 {
		t.Fatalf("expected at least run_started + terminal events, got %d", len(events))
	}

	if events[0].Type != trace.EventRunStarted {
		t.Fatalf("expected first event to be run_started, got %q", events[0].Type)
	}

	for i, event := range events {
		if i == 0 {
			continue
		}
		if event.Type == trace.EventRunStarted {
			t.Fatalf("expected exactly one leading run_started event")
		}
	}

	if events[0].RunID != started.RunID {
		t.Fatalf("event run_id mismatch: got %q want %q", events[0].RunID, started.RunID)
	}
}

func TestRunMetadata(t *testing.T) {
	server := newFinalOnlyResponsesServer(t, "metadata test output")
	defer server.Close()

	artifactsRoot := t.TempDir()
	allowlist := []string{"kv", "shell.exec"}
	budgets := runtime.Budgets{MaxSteps: 7, MaxTokens: 123, Timeout: 2 * time.Second}
	secret := "sk-secret-never-persist"

	var started runStartedInfo
	_, err := invokeRuntimeRun(context.Background(), runInvocation{
		Input:         "hello",
		AdapterCfg:    openai.Config{APIKey: secret, BaseURL: server.URL, Model: "gpt-metadata", OrgID: "org-1", ProjectID: "proj-1"},
		ToolAllowlist: allowlist,
		Budgets:       budgets,
		ArtifactsRoot: artifactsRoot,
		OnRunStarted: func(info runStartedInfo) {
			started = info
		},
	})
	if err != nil {
		t.Fatalf("invokeRuntimeRun returned error: %v", err)
	}

	paths := store.RunPaths(artifactsRoot, started.RunID)
	raw, err := os.ReadFile(paths.MetadataJSON)
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}

	if strings.Contains(string(raw), secret) {
		t.Fatalf("metadata leaked API key")
	}

	if strings.Contains(string(raw), "api_key") {
		t.Fatalf("metadata should not include api_key fields")
	}

	var metadata runMetadata
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatalf("decode metadata.json: %v", err)
	}

	if metadata.RunID != started.RunID {
		t.Fatalf("unexpected metadata run_id: got %q want %q", metadata.RunID, started.RunID)
	}

	if metadata.Adapter.Provider != "openai_responses" {
		t.Fatalf("unexpected adapter provider: %q", metadata.Adapter.Provider)
	}

	if metadata.Adapter.Model != "gpt-metadata" {
		t.Fatalf("unexpected adapter model: %q", metadata.Adapter.Model)
	}

	if metadata.Adapter.BaseURL != server.URL {
		t.Fatalf("unexpected adapter base_url: got %q want %q", metadata.Adapter.BaseURL, server.URL)
	}

	if metadata.Adapter.OrgID != "org-1" || metadata.Adapter.ProjectID != "proj-1" {
		t.Fatalf("unexpected org/project metadata: %#v", metadata.Adapter)
	}

	if !reflect.DeepEqual(metadata.Runtime.ToolAllowlist, allowlist) {
		t.Fatalf("unexpected allowlist metadata: got %#v want %#v", metadata.Runtime.ToolAllowlist, allowlist)
	}

	if metadata.Runtime.Budgets.MaxSteps != budgets.MaxSteps || metadata.Runtime.Budgets.MaxTokens != budgets.MaxTokens || metadata.Runtime.Budgets.TimeoutMS != budgets.Timeout.Milliseconds() {
		t.Fatalf("unexpected budget metadata: %#v", metadata.Runtime.Budgets)
	}

	if metadata.Terminal.EventType != trace.EventRunFinished || metadata.Terminal.Status != "success" {
		t.Fatalf("unexpected terminal metadata: %#v", metadata.Terminal)
	}
}

func TestRunIDOutput(t *testing.T) {
	server := newFinalOnlyResponsesServer(t, "cli output test")
	defer server.Close()

	artifactsRoot := t.TempDir()
	deps := runDeps{
		envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"}),
		invoke: func(ctx context.Context, invocation runInvocation) (runtime.Result, error) {
			invocation.ArtifactsRoot = artifactsRoot
			return invokeRuntimeRun(ctx, invocation)
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := executeWithDeps(context.Background(), []string{"run", "--input", "hello", "--base-url", server.URL, "--model", "gpt-cli"}, &stdout, &stderr, deps)
	if err != nil {
		t.Fatalf("executeWithDeps returned error: %v", err)
	}

	out := stdout.String()
	if strings.Count(out, "run_id:") != 1 {
		t.Fatalf("expected exactly one run_id line, got output %q", out)
	}
	if strings.Count(out, "artifacts:") != 1 {
		t.Fatalf("expected exactly one artifacts line, got output %q", out)
	}

	runID := lineValue(out, "run_id:")
	artifactDir := lineValue(out, "artifacts:")
	if runID == "" || artifactDir == "" {
		t.Fatalf("expected run_id and artifacts lines, got output %q", out)
	}

	if !strings.Contains(out, "cli output test") {
		t.Fatalf("expected final output in stdout, got %q", out)
	}

	if strings.Index(out, "run_id:") > strings.Index(out, "cli output test") {
		t.Fatalf("expected run_id to print before final output, got %q", out)
	}

	paths := store.RunPaths(artifactsRoot, runID)
	if artifactDir != paths.RunDir {
		t.Fatalf("printed artifact dir mismatch: got %q want %q", artifactDir, paths.RunDir)
	}

	for _, path := range []string{paths.EventsJSONL, paths.StateJSON, paths.MetadataJSON} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected readable artifact %q: %v", path, err)
		}
	}
}

func TestRunArtifactsPersistNilStateMapsWhenUnchanged(t *testing.T) {
	server := newFinalOnlyResponsesServer(t, "persist nil maps")
	defer server.Close()

	artifactsRoot := t.TempDir()

	var started runStartedInfo
	_, err := invokeRuntimeRun(context.Background(), runInvocation{
		Input:         "hello",
		AdapterCfg:    openai.Config{APIKey: "sk-test", BaseURL: server.URL, Model: "gpt-nil-maps"},
		ToolAllowlist: []string{"kv"},
		ArtifactsRoot: artifactsRoot,
		OnRunStarted: func(info runStartedInfo) {
			started = info
		},
	})
	if err != nil {
		t.Fatalf("invokeRuntimeRun returned error: %v", err)
	}

	paths := store.RunPaths(artifactsRoot, started.RunID)
	raw, err := os.ReadFile(paths.StateJSON)
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}

	var persisted runtime.State
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("decode state.json: %v", err)
	}

	if persisted.Scratch != nil {
		t.Fatalf("expected nil scratch map, got %#v", persisted.Scratch)
	}
	if persisted.Artifacts != nil {
		t.Fatalf("expected nil artifacts map, got %#v", persisted.Artifacts)
	}
	if persisted.Vars != nil {
		t.Fatalf("expected nil vars map, got %#v", persisted.Vars)
	}
	if persisted.Meta != nil {
		t.Fatalf("expected nil meta map, got %#v", persisted.Meta)
	}
	if persisted.Tags != nil {
		t.Fatalf("expected nil tags map, got %#v", persisted.Tags)
	}
	if persisted.Flags != nil {
		t.Fatalf("expected nil flags map, got %#v", persisted.Flags)
	}
	if persisted.Numbers != nil {
		t.Fatalf("expected nil numbers map, got %#v", persisted.Numbers)
	}
}

func TestRunCommandTokenBudgetHaltUsesProviderUsage(t *testing.T) {
	server := newFinalOnlyResponsesServerWithUsage(t, "token capped", map[string]any{
		"input_tokens":  1,
		"output_tokens": 4,
		"total_tokens":  5,
	})
	defer server.Close()

	artifactsRoot := t.TempDir()
	deps := runDeps{
		envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"}),
		invoke: func(ctx context.Context, invocation runInvocation) (runtime.Result, error) {
			invocation.ArtifactsRoot = artifactsRoot
			return invokeRuntimeRun(ctx, invocation)
		},
	}

	code, stdout, stderr := commandExitCode([]string{
		"run",
		"--input", "hello",
		"--base-url", server.URL,
		"--model", "gpt-cli",
		"--max-tokens", "1",
	}, deps)
	if code != 1 {
		t.Fatalf("expected non-zero exit for token-budget halt, got %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "token budget exhausted") {
		t.Fatalf("expected token-budget error in stderr, got %q", stderr)
	}

	runID := lineValue(stdout, "run_id:")
	if runID == "" {
		t.Fatalf("expected run_id in stdout, got %q", stdout)
	}

	metadataPath := store.RunPaths(artifactsRoot, runID).MetadataJSON
	raw, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}

	var metadata runMetadata
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}

	if metadata.Terminal.EventType != trace.EventRunFinished {
		t.Fatalf("unexpected terminal event type: %#v", metadata.Terminal)
	}
	if metadata.Terminal.Status != "halted" || metadata.Terminal.Reason != "token_budget_exhausted" {
		t.Fatalf("expected token-budget halt terminal metadata, got %#v", metadata.Terminal)
	}
}

func newFinalOnlyResponsesServer(t *testing.T, finalText string) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/responses" {
			t.Fatalf("expected /responses endpoint, got %s", r.URL.Path)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "resp-final",
			"output": []any{
				map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "output_text", "text": finalText},
					},
				},
			},
		})
	}))
}

func newFinalOnlyResponsesServerWithUsage(t *testing.T, finalText string, usage map[string]any) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/responses" {
			t.Fatalf("expected /responses endpoint, got %s", r.URL.Path)
		}

		payload := map[string]any{
			"id": "resp-final",
			"output": []any{
				map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "output_text", "text": finalText},
					},
				},
			},
		}
		if usage != nil {
			payload["usage"] = usage
		}

		_ = json.NewEncoder(w).Encode(payload)
	}))
}

func lineValue(output, prefix string) string {
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}
