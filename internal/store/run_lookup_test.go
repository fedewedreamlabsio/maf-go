package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestRunLookupResolvesCompleteArtifactSet(t *testing.T) {
	runID := "run-lookup-success"
	root := t.TempDir()
	paths := createValidArtifacts(t, root, runID)

	artifacts, err := LoadRunArtifacts(root, runID)
	if err != nil {
		t.Fatalf("LoadRunArtifacts returned error: %v", err)
	}

	if artifacts.Paths.RunDir != paths.RunDir {
		t.Fatalf("unexpected run dir: got %q want %q", artifacts.Paths.RunDir, paths.RunDir)
	}

	if len(artifacts.Events) != 1 || artifacts.Events[0].Type != trace.EventRunStarted {
		t.Fatalf("unexpected events payload: %#v", artifacts.Events)
	}
}

func TestRunLookupRejectsTraversalLikeRunID(t *testing.T) {
	_, err := LoadRunArtifacts(t.TempDir(), "../outside")
	if err == nil {
		t.Fatal("expected traversal-like run_id to be rejected")
	}

	if !errors.Is(err, ErrInvalidRunID) {
		t.Fatalf("expected ErrInvalidRunID, got %v", err)
	}
}

func TestCorruptArtifacts(t *testing.T) {
	runID := "run-corrupt"
	root := t.TempDir()
	paths := createValidArtifacts(t, root, runID)

	if err := os.WriteFile(paths.EventsJSONL, []byte("not-json\n"), 0o644); err != nil {
		t.Fatalf("write corrupt events: %v", err)
	}

	_, err := LoadRunArtifacts(root, runID)
	if err == nil {
		t.Fatal("expected error for corrupt artifacts")
	}

	if !errors.Is(err, ErrCorruptArtifacts) {
		t.Fatalf("expected ErrCorruptArtifacts, got %v", err)
	}

	if !strings.Contains(strings.ToLower(err.Error()), "corrupt") {
		t.Fatalf("expected actionable corrupt message, got %q", err.Error())
	}
}

func TestCorruptArtifactsRejectSemanticStateShape(t *testing.T) {
	runID := "run-corrupt-semantic-state"
	root := t.TempDir()
	paths := createValidArtifacts(t, root, runID)

	if err := os.WriteFile(paths.StateJSON, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write semantically invalid state: %v", err)
	}

	_, err := LoadRunArtifacts(root, runID)
	if err == nil {
		t.Fatal("expected error for semantically invalid state")
	}

	if !errors.Is(err, ErrCorruptArtifacts) {
		t.Fatalf("expected ErrCorruptArtifacts, got %v", err)
	}

	if !strings.Contains(err.Error(), "state.json") {
		t.Fatalf("expected state.json context, got %q", err.Error())
	}
}

func TestCorruptArtifactsRejectSemanticMetadataShape(t *testing.T) {
	runID := "run-corrupt-semantic-metadata"
	root := t.TempDir()
	paths := createValidArtifacts(t, root, runID)

	metadataRaw, err := json.Marshal(map[string]any{
		"artifact_dir": paths.RunDir,
	})
	if err != nil {
		t.Fatalf("marshal semantically invalid metadata: %v", err)
	}
	if err := os.WriteFile(paths.MetadataJSON, append(metadataRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write semantically invalid metadata: %v", err)
	}

	_, err = LoadRunArtifacts(root, runID)
	if err == nil {
		t.Fatal("expected error for semantically invalid metadata")
	}

	if !errors.Is(err, ErrCorruptArtifacts) {
		t.Fatalf("expected ErrCorruptArtifacts, got %v", err)
	}

	if !strings.Contains(err.Error(), "metadata.json") {
		t.Fatalf("expected metadata.json context, got %q", err.Error())
	}
}

func TestCorruptArtifactsRejectMismatchedEmbeddedRunID(t *testing.T) {
	root := t.TempDir()
	sourceRunID := "run-source"
	targetRunID := "run-target"

	sourcePaths := createValidArtifacts(t, root, sourceRunID)
	targetPaths := RunPaths(root, targetRunID)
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

	_, err := LoadRunArtifacts(root, targetRunID)
	if err == nil {
		t.Fatal("expected error for mismatched embedded run_id")
	}

	if !errors.Is(err, ErrCorruptArtifacts) {
		t.Fatalf("expected ErrCorruptArtifacts, got %v", err)
	}

	if !strings.Contains(strings.ToLower(err.Error()), "run_id") {
		t.Fatalf("expected run_id mismatch context, got %q", err.Error())
	}
}

func createValidArtifacts(t *testing.T, root, runID string) Paths {
	t.Helper()

	paths := RunPaths(root, runID)
	if err := os.MkdirAll(paths.RunDir, 0o755); err != nil {
		t.Fatalf("mkdir run dir: %v", err)
	}

	writer, err := trace.OpenStore(paths.EventsJSONL)
	if err != nil {
		t.Fatalf("open trace store: %v", err)
	}
	if err := writer.Append(trace.NewEvent(runID, trace.EventRunStarted, map[string]any{"input": "hello"})); err != nil {
		t.Fatalf("append run_started: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close trace store: %v", err)
	}

	stateRaw, err := json.Marshal(runtime.State{Messages: []runtime.Message{{Role: "assistant", Content: "done"}}})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(paths.StateJSON, append(stateRaw, '\n'), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	metadataRaw, err := json.Marshal(map[string]any{
		"run_id":       runID,
		"artifact_dir": filepath.Join(root, runID),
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
