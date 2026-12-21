package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/adapters/openai"
	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestExecuteHelp(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	err := Execute(context.Background(), nil, &stdout, &stderr)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}

	if !strings.Contains(stdout.String(), "Usage: maf") {
		t.Fatalf("expected usage in stdout, got %q", stdout.String())
	}
}

func TestExecuteUnknownCommand(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	err := Execute(context.Background(), []string{"unknown"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for unknown command")
	}

	if !strings.Contains(stderr.String(), "Usage: maf") {
		t.Fatalf("expected usage in stderr, got %q", stderr.String())
	}
}

func TestRunCommandValidation(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		env         map[string]string
		errorSubstr string
	}{
		{
			name:        "missing required input",
			args:        []string{"run"},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "missing required --input",
		},
		{
			name:        "malformed max steps",
			args:        []string{"run", "--input", "hello", "--max-steps", "abc"},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "invalid run flags",
		},
		{
			name:        "negative max tokens",
			args:        []string{"run", "--input", "hello", "--max-tokens", "-1"},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "--max-tokens must be >= 0",
		},
		{
			name:        "explicitly empty model override",
			args:        []string{"run", "--input", "hello", "--model="},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "--model override cannot be empty",
		},
		{
			name:        "malformed timeout",
			args:        []string{"run", "--input", "hello", "--timeout", "not-a-duration"},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "invalid --timeout value",
		},
		{
			name:        "explicitly blank tools allowlist",
			args:        []string{"run", "--input", "hello", "--tools", "   "},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "--tools cannot be blank",
		},
		{
			name:        "bad tool allowlist entry",
			args:        []string{"run", "--input", "hello", "--tools", "kv,not.real"},
			env:         map[string]string{"OPENAI_API_KEY": "sk-test"},
			errorSubstr: "unknown tool \"not.real\"",
		},
		{
			name:        "missing credentials",
			args:        []string{"run", "--input", "hello"},
			env:         map[string]string{},
			errorSubstr: "OPENAI_API_KEY",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			invokeCalls := 0

			deps := runDeps{
				envLookup: mapLookup(tc.env),
				invoke: func(_ context.Context, _ runInvocation) (runtime.Result, error) {
					invokeCalls++
					return runtime.Result{FinalOutput: "should-not-run"}, nil
				},
			}

			var stdout bytes.Buffer
			var stderr bytes.Buffer

			err := executeWithDeps(context.Background(), tc.args, &stdout, &stderr, deps)
			if err == nil {
				t.Fatalf("expected error")
			}

			if !strings.Contains(err.Error(), tc.errorSubstr) {
				t.Fatalf("expected error containing %q, got %q", tc.errorSubstr, err.Error())
			}

			if invokeCalls != 0 {
				t.Fatalf("expected run invocation to be blocked during startup validation, got %d calls", invokeCalls)
			}
		})
	}
}

func TestRunCommandConfig(t *testing.T) {
	t.Run("passes runtime controls through deterministically", func(t *testing.T) {
		captured := runInvocation{}

		deps := runDeps{
			envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"}),
			invoke: func(_ context.Context, invocation runInvocation) (runtime.Result, error) {
				captured = invocation
				return runtime.Result{FinalOutput: "final answer"}, nil
			},
		}

		args := []string{
			"run",
			"--input", "hello world",
			"--model", "gpt-run",
			"--base-url", "http://127.0.0.1:3100/v1",
			"--max-steps", "5",
			"--max-tokens", "210",
			"--timeout", "3s",
			"--tools", "kv,fs.read,shell.exec",
		}

		var stdout bytes.Buffer
		var stderr bytes.Buffer

		err := executeWithDeps(context.Background(), args, &stdout, &stderr, deps)
		if err != nil {
			t.Fatalf("executeWithDeps returned error: %v", err)
		}

		if captured.Input != "hello world" {
			t.Fatalf("unexpected input: %q", captured.Input)
		}

		if captured.AdapterCfg.APIKey != "sk-test" {
			t.Fatalf("expected api key from env, got %q", captured.AdapterCfg.APIKey)
		}

		if captured.AdapterCfg.Model != "gpt-run" {
			t.Fatalf("expected model override, got %q", captured.AdapterCfg.Model)
		}

		if captured.AdapterCfg.BaseURL != "http://127.0.0.1:3100/v1" {
			t.Fatalf("expected base-url override, got %q", captured.AdapterCfg.BaseURL)
		}

		expectedAllowlist := []string{"kv", "fs.read", "shell.exec"}
		if !reflect.DeepEqual(captured.ToolAllowlist, expectedAllowlist) {
			t.Fatalf("unexpected tool allowlist: got %#v want %#v", captured.ToolAllowlist, expectedAllowlist)
		}

		if captured.Budgets.MaxSteps != 5 || captured.Budgets.MaxTokens != 210 || captured.Budgets.Timeout != 3*time.Second {
			t.Fatalf("unexpected budgets: %#v", captured.Budgets)
		}

		if !strings.Contains(stdout.String(), "final answer") {
			t.Fatalf("expected final output on stdout, got %q", stdout.String())
		}
	})

	t.Run("defaults to in-memory kv when --tools is omitted", func(t *testing.T) {
		captured := runInvocation{}

		deps := runDeps{
			envLookup: mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"}),
			invoke: func(_ context.Context, invocation runInvocation) (runtime.Result, error) {
				captured = invocation
				return runtime.Result{FinalOutput: "ok"}, nil
			},
		}

		err := executeWithDeps(context.Background(), []string{"run", "--input", "hello"}, ioDiscardBuffer{}, ioDiscardBuffer{}, deps)
		if err != nil {
			t.Fatalf("executeWithDeps returned error: %v", err)
		}

		expected := []string{"kv"}
		if !reflect.DeepEqual(captured.ToolAllowlist, expected) {
			t.Fatalf("unexpected default allowlist: got %#v want %#v", captured.ToolAllowlist, expected)
		}
	})
}

func TestRunExitCodes(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		env            map[string]string
		invokeErr      error
		invokeResult   runtime.Result
		expectedCode   int
		expectedStderr string
	}{
		{
			name:         "successful final answer exits zero",
			args:         []string{"run", "--input", "hello"},
			env:          map[string]string{"OPENAI_API_KEY": "sk-test"},
			invokeResult: runtime.Result{FinalOutput: "done"},
			expectedCode: 0,
		},
		{
			name:           "runtime failure exits non-zero",
			args:           []string{"run", "--input", "hello"},
			env:            map[string]string{"OPENAI_API_KEY": "sk-test"},
			invokeErr:      fmt.Errorf("%w: used 200 exceeds max 100", runtime.ErrTokenBudgetExceeded),
			expectedCode:   1,
			expectedStderr: "token budget exhausted",
		},
		{
			name:           "startup validation failure exits non-zero",
			args:           []string{"run"},
			env:            map[string]string{"OPENAI_API_KEY": "sk-test"},
			expectedCode:   1,
			expectedStderr: "missing required --input",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := runDeps{
				envLookup: mapLookup(tc.env),
				invoke: func(_ context.Context, _ runInvocation) (runtime.Result, error) {
					if tc.invokeErr != nil {
						return runtime.Result{}, tc.invokeErr
					}
					return tc.invokeResult, nil
				},
			}

			code, _, stderr := commandExitCode(tc.args, deps)
			if code != tc.expectedCode {
				t.Fatalf("unexpected exit code: got %d want %d", code, tc.expectedCode)
			}

			if tc.expectedStderr != "" && !strings.Contains(stderr, tc.expectedStderr) {
				t.Fatalf("expected stderr to contain %q, got %q", tc.expectedStderr, stderr)
			}
		})
	}
}

func TestRunStreaming(t *testing.T) {
	server := newFinalOnlyResponsesServer(t, "streamed final output")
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
		"--input", "stream please",
		"--base-url", server.URL,
		"--model", "gpt-stream",
		"--stream",
	}, deps)
	if code != 0 {
		t.Fatalf("expected stream run to succeed, code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	runID := lineValue(stdout, "run_id:")
	if runID == "" {
		t.Fatalf("expected run_id in stdout, got %q", stdout)
	}

	streamed, err := parseStreamedEvents(stdout)
	if err != nil {
		t.Fatalf("parse streamed events: %v", err)
	}
	if len(streamed) == 0 {
		t.Fatalf("expected streamed lifecycle events, got stdout=%q", stdout)
	}

	terminalCount := 0
	terminalIndex := -1
	nonTerminalBeforeTerminal := 0
	for i, event := range streamed {
		if isTerminalStreamEvent(event) {
			terminalCount++
			terminalIndex = i
			continue
		}
		nonTerminalBeforeTerminal++
	}

	if terminalCount != 1 {
		t.Fatalf("expected exactly one terminal streamed event, got %d", terminalCount)
	}
	if terminalIndex != len(streamed)-1 {
		t.Fatalf("expected terminal streamed event to be last, got index=%d of %d", terminalIndex, len(streamed))
	}
	if nonTerminalBeforeTerminal == 0 {
		t.Fatalf("expected at least one non-terminal streamed event before terminal")
	}

	firstEventIndex := strings.Index(stdout, "event:")
	finalOutputIndex := strings.Index(stdout, "streamed final output")
	if firstEventIndex < 0 || finalOutputIndex < 0 || firstEventIndex > finalOutputIndex {
		t.Fatalf("expected non-terminal streamed output before final output, stdout=%q", stdout)
	}

	persisted, err := trace.ReadAll(store.RunPaths(artifactsRoot, runID).EventsJSONL)
	if err != nil {
		t.Fatalf("read persisted trace: %v", err)
	}

	streamTypes := make([]string, 0, len(streamed))
	for _, event := range streamed {
		streamTypes = append(streamTypes, event.Type)
	}

	persistedTypes := make([]string, 0, len(persisted))
	for _, event := range persisted {
		persistedTypes = append(persistedTypes, event.Type)
	}

	if !reflect.DeepEqual(streamTypes, persistedTypes) {
		t.Fatalf("expected stream event order to match persisted trace, got stream=%v persisted=%v", streamTypes, persistedTypes)
	}
}

func commandExitCode(args []string, deps runDeps) (int, string, string) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	err := executeWithDeps(context.Background(), args, &stdout, &stderr, deps)
	if err != nil {
		_, _ = fmt.Fprintf(&stderr, "error: %v\n", err)
		return 1, stdout.String(), stderr.String()
	}

	return 0, stdout.String(), stderr.String()
}

func parseStreamedEvents(output string) ([]trace.Event, error) {
	events := make([]trace.Event, 0)
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "event:") {
			continue
		}

		raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
		if raw == "" {
			continue
		}

		var event trace.Event
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return nil, err
		}

		events = append(events, event)
	}

	return events, nil
}

func isTerminalStreamEvent(event trace.Event) bool {
	switch event.Type {
	case trace.EventRunFinished, trace.EventError:
		return true
	case trace.EventToolResult:
		status, _ := event.Payload["status"].(string)
		return strings.EqualFold(strings.TrimSpace(status), "failure")
	default:
		return false
	}
}

func mapLookup(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

type ioDiscardBuffer struct{}

func (ioDiscardBuffer) Write(p []byte) (int, error) {
	return len(p), nil
}

func TestOpenAIRuntimeAdapterShape(t *testing.T) {
	adapter := &openAIRuntimeAdapter{adapter: nil}
	_, err := adapter.Complete(context.Background(), runtime.ModelRequest{})
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected adapter-not-configured error, got %v", err)
	}

	definitions := toolDefinitionsForAllowlist([]string{"kv", "shell.exec"})
	if len(definitions) != 2 {
		t.Fatalf("expected 2 tool definitions, got %d", len(definitions))
	}

	if definitions[0].Name != "kv" || definitions[1].Name != "shell.exec" {
		t.Fatalf("expected deterministic tool definition order, got %#v", definitions)
	}

	cfg, err := openai.ConfigFromEnv(openai.RuntimeSettings{}, mapLookup(map[string]string{"OPENAI_API_KEY": "sk-test"}))
	if err != nil {
		t.Fatalf("ConfigFromEnv returned error: %v", err)
	}

	if cfg.Model == "" {
		t.Fatalf("expected normalized default model")
	}
}
