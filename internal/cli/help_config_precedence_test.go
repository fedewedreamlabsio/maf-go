package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/adapters/openai"
	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
)

func TestCLIHelp(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		usageSubstr string
	}{
		{name: "root usage", args: nil, usageSubstr: "Usage: maf <command>"},
		{name: "root help flag", args: []string{"--help"}, usageSubstr: "Usage: maf <command>"},
		{name: "run help", args: []string{"run", "--help"}, usageSubstr: "Usage: maf run --input <text> [flags]"},
		{name: "replay help", args: []string{"replay", "--help"}, usageSubstr: "Usage: maf replay --run-id <id>"},
		{name: "trace help", args: []string{"trace", "--help"}, usageSubstr: "Usage: maf trace --run-id <id>"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			invokeCalls := 0
			lookupCalls := 0
			envCalls := 0

			deps := runDeps{
				envLookup: func(string) string {
					envCalls++
					return ""
				},
				invoke: func(context.Context, runInvocation) (runtime.Result, error) {
					invokeCalls++
					return runtime.Result{}, nil
				},
				lookupRun: func(string, string) (store.RunArtifacts, error) {
					lookupCalls++
					return store.RunArtifacts{}, nil
				},
			}

			var stdout bytes.Buffer
			var stderr bytes.Buffer
			err := executeWithDeps(context.Background(), tc.args, &stdout, &stderr, deps)
			if err != nil {
				t.Fatalf("executeWithDeps returned error: %v", err)
			}

			if !strings.Contains(stdout.String(), tc.usageSubstr) {
				t.Fatalf("expected usage %q in stdout, got %q", tc.usageSubstr, stdout.String())
			}

			if stderr.Len() != 0 {
				t.Fatalf("expected empty stderr for help paths, got %q", stderr.String())
			}

			if invokeCalls != 0 {
				t.Fatalf("help path should not invoke runtime, got %d calls", invokeCalls)
			}
			if lookupCalls != 0 {
				t.Fatalf("help path should not load artifacts, got %d calls", lookupCalls)
			}
			if envCalls != 0 {
				t.Fatalf("help path should not resolve environment, got %d calls", envCalls)
			}
		})
	}
}

func TestUnknownSubcommand(t *testing.T) {
	invokeCalls := 0
	lookupCalls := 0
	envCalls := 0

	deps := runDeps{
		envLookup: func(string) string {
			envCalls++
			return ""
		},
		invoke: func(context.Context, runInvocation) (runtime.Result, error) {
			invokeCalls++
			return runtime.Result{}, nil
		},
		lookupRun: func(string, string) (store.RunArtifacts, error) {
			lookupCalls++
			return store.RunArtifacts{}, nil
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := executeWithDeps(context.Background(), []string{"not-a-command"}, &stdout, &stderr, deps)
	if err == nil {
		t.Fatalf("expected unknown subcommand error")
	}

	if !strings.Contains(err.Error(), "unknown subcommand") {
		t.Fatalf("expected unknown subcommand error, got %q", err.Error())
	}

	if !strings.Contains(stderr.String(), "Usage: maf <command>") {
		t.Fatalf("expected usage in stderr, got %q", stderr.String())
	}

	if invokeCalls != 0 {
		t.Fatalf("unknown subcommand should not invoke runtime, got %d calls", invokeCalls)
	}
	if lookupCalls != 0 {
		t.Fatalf("unknown subcommand should not load artifacts, got %d calls", lookupCalls)
	}
	if envCalls != 0 {
		t.Fatalf("unknown subcommand should not resolve environment, got %d calls", envCalls)
	}
}

func TestConfigPrecedence(t *testing.T) {
	t.Run("defaults are deterministic and inspectable", func(t *testing.T) {
		cfg, err := openai.ConfigFromEnv(openai.RuntimeSettings{APIKey: "sk-test"}, mapLookup(map[string]string{}))
		if err != nil {
			t.Fatalf("ConfigFromEnv returned error: %v", err)
		}

		metadata := buildRunMetadata("run-default", store.RunPaths(t.TempDir(), "run-default"), cfg, []string{"kv"}, runtime.Budgets{})
		if metadata.Adapter.Model != openai.DefaultModel {
			t.Fatalf("expected default model %q, got %q", openai.DefaultModel, metadata.Adapter.Model)
		}
		if metadata.Adapter.BaseURL != openai.DefaultBaseURL {
			t.Fatalf("expected default base URL %q, got %q", openai.DefaultBaseURL, metadata.Adapter.BaseURL)
		}
	})

	t.Run("env overrides defaults and persists effective values", func(t *testing.T) {
		server := newFinalOnlyResponsesServer(t, "env precedence output")
		defer server.Close()

		metadata := runAndReadMetadata(t, []string{"run", "--input", "hello from env"}, map[string]string{
			"OPENAI_API_KEY":  "sk-test",
			"OPENAI_BASE_URL": server.URL,
			"OPENAI_MODEL":    "gpt-env-precedence",
		})

		if metadata.Adapter.Model != "gpt-env-precedence" {
			t.Fatalf("expected model from env, got %q", metadata.Adapter.Model)
		}
		if metadata.Adapter.BaseURL != server.URL {
			t.Fatalf("expected base URL from env, got %q", metadata.Adapter.BaseURL)
		}
		if !reflect.DeepEqual(metadata.Runtime.ToolAllowlist, []string{"kv"}) {
			t.Fatalf("expected default tool allowlist in metadata, got %#v", metadata.Runtime.ToolAllowlist)
		}
	})

	t.Run("flags override env and persist effective values", func(t *testing.T) {
		envServer := newFinalOnlyResponsesServer(t, "env should be ignored")
		defer envServer.Close()

		flagServer := newFinalOnlyResponsesServer(t, "flags take precedence")
		defer flagServer.Close()

		metadata := runAndReadMetadata(t, []string{
			"run",
			"--input", "hello from flags",
			"--model", "gpt-flag-precedence",
			"--base-url", flagServer.URL,
			"--max-steps", "9",
			"--max-tokens", "42",
			"--timeout", "5s",
			"--tools", "kv,fs.read",
		}, map[string]string{
			"OPENAI_API_KEY":  "sk-test",
			"OPENAI_BASE_URL": envServer.URL,
			"OPENAI_MODEL":    "gpt-env-ignored",
		})

		if metadata.Adapter.Model != "gpt-flag-precedence" {
			t.Fatalf("expected model from flags, got %q", metadata.Adapter.Model)
		}
		if metadata.Adapter.BaseURL != flagServer.URL {
			t.Fatalf("expected base URL from flags, got %q", metadata.Adapter.BaseURL)
		}

		expectedAllowlist := []string{"kv", "fs.read"}
		if !reflect.DeepEqual(metadata.Runtime.ToolAllowlist, expectedAllowlist) {
			t.Fatalf("unexpected allowlist metadata: got %#v want %#v", metadata.Runtime.ToolAllowlist, expectedAllowlist)
		}

		if metadata.Runtime.Budgets.MaxSteps != 9 || metadata.Runtime.Budgets.MaxTokens != 42 || metadata.Runtime.Budgets.TimeoutMS != 5000 {
			t.Fatalf("unexpected budget metadata: %#v", metadata.Runtime.Budgets)
		}
	})
}

func runAndReadMetadata(t *testing.T, args []string, env map[string]string) runMetadata {
	t.Helper()

	artifactsRoot := t.TempDir()
	deps := runDeps{
		envLookup: mapLookup(env),
		invoke: func(ctx context.Context, invocation runInvocation) (runtime.Result, error) {
			invocation.ArtifactsRoot = artifactsRoot
			return invokeRuntimeRun(ctx, invocation)
		},
	}

	code, stdout, stderr := commandExitCode(args, deps)
	if code != 0 {
		t.Fatalf("expected command to succeed, code=%d stdout=%q stderr=%q", code, stdout, stderr)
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

	return metadata
}
