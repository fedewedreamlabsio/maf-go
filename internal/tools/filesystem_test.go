package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestFilesystemTools(t *testing.T) {
	newExecutor := func(t *testing.T) *Executor {
		t.Helper()

		registry := NewRegistry()
		if err := registry.Register(NewFSReadTool()); err != nil {
			t.Fatalf("register fs.read: %v", err)
		}
		if err := registry.Register(NewFSWriteTool()); err != nil {
			t.Fatalf("register fs.write: %v", err)
		}
		if err := registry.Register(NewFSListTool()); err != nil {
			t.Fatalf("register fs.list: %v", err)
		}

		executor, err := NewExecutor("run-fs", registry, []string{"fs.read", "fs.write", "fs.list"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		return executor
	}

	t.Run("write then read and list reflect filesystem", func(t *testing.T) {
		tmpDir := t.TempDir()
		filePath := filepath.Join(tmpDir, "note.txt")

		executor := newExecutor(t)

		writeOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-write",
			Tool: "fs.write",
			Input: map[string]any{
				"path":    filePath,
				"content": "hello filesystem\nline two",
			},
		})
		if err != nil {
			t.Fatalf("execute fs.write: %v", err)
		}
		if !writeOutcome.Succeeded() {
			t.Fatalf("expected successful fs.write, got failure: %+v", writeOutcome.Failure)
		}

		readOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-read",
			Tool: "fs.read",
			Input: map[string]any{
				"path": filePath,
			},
		})
		if err != nil {
			t.Fatalf("execute fs.read: %v", err)
		}
		if !readOutcome.Succeeded() {
			t.Fatalf("expected successful fs.read, got failure: %+v", readOutcome.Failure)
		}

		if got := readOutcome.Output["content"]; got != "hello filesystem\nline two" {
			t.Fatalf("unexpected fs.read content: %#v", got)
		}

		listOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-list",
			Tool: "fs.list",
			Input: map[string]any{
				"path": tmpDir,
			},
		})
		if err != nil {
			t.Fatalf("execute fs.list: %v", err)
		}
		if !listOutcome.Succeeded() {
			t.Fatalf("expected successful fs.list, got failure: %+v", listOutcome.Failure)
		}

		entries := asStringSlice(t, listOutcome.Output["entries"])
		if !reflect.DeepEqual(entries, []string{"note.txt"}) {
			t.Fatalf("unexpected fs.list entries: %#v", entries)
		}
	})

	t.Run("missing paths fail explicitly and do not corrupt unrelated files", func(t *testing.T) {
		tmpDir := t.TempDir()
		unrelatedPath := filepath.Join(tmpDir, "unrelated.txt")
		if err := os.WriteFile(unrelatedPath, []byte("do not modify"), 0o644); err != nil {
			t.Fatalf("seed unrelated file: %v", err)
		}

		executor := newExecutor(t)

		readMissing, err := executor.Execute(context.Background(), Call{
			ID:   "call-read-missing",
			Tool: "fs.read",
			Input: map[string]any{
				"path": filepath.Join(tmpDir, "missing.txt"),
			},
		})
		if err != nil {
			t.Fatalf("execute fs.read missing: %v", err)
		}
		if readMissing.Succeeded() || readMissing.Failure == nil {
			t.Fatalf("expected fs.read missing failure, got: %#v", readMissing)
		}
		if readMissing.Failure.Classification != "not_found" {
			t.Fatalf("unexpected fs.read missing classification: %q", readMissing.Failure.Classification)
		}
		if !strings.Contains(readMissing.Failure.Message, "path does not exist") {
			t.Fatalf("unexpected fs.read missing message: %q", readMissing.Failure.Message)
		}

		listMissing, err := executor.Execute(context.Background(), Call{
			ID:   "call-list-missing",
			Tool: "fs.list",
			Input: map[string]any{
				"path": filepath.Join(tmpDir, "missing-dir"),
			},
		})
		if err != nil {
			t.Fatalf("execute fs.list missing: %v", err)
		}
		if listMissing.Succeeded() || listMissing.Failure == nil {
			t.Fatalf("expected fs.list missing failure, got: %#v", listMissing)
		}
		if listMissing.Failure.Classification != "not_found" {
			t.Fatalf("unexpected fs.list missing classification: %q", listMissing.Failure.Classification)
		}

		writeMissingParentPath := filepath.Join(tmpDir, "missing-parent", "new.txt")
		writeMissing, err := executor.Execute(context.Background(), Call{
			ID:   "call-write-missing-parent",
			Tool: "fs.write",
			Input: map[string]any{
				"path":    writeMissingParentPath,
				"content": "should fail",
			},
		})
		if err != nil {
			t.Fatalf("execute fs.write missing parent: %v", err)
		}
		if writeMissing.Succeeded() || writeMissing.Failure == nil {
			t.Fatalf("expected fs.write missing-parent failure, got: %#v", writeMissing)
		}
		if writeMissing.Failure.Classification != "not_found" {
			t.Fatalf("unexpected fs.write missing classification: %q", writeMissing.Failure.Classification)
		}

		unrelatedBytes, err := os.ReadFile(unrelatedPath)
		if err != nil {
			t.Fatalf("read unrelated file after failures: %v", err)
		}
		if string(unrelatedBytes) != "do not modify" {
			t.Fatalf("unrelated file content changed: %q", string(unrelatedBytes))
		}
		if _, err := os.Stat(writeMissingParentPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected file created on fs.write failure: stat err=%v", err)
		}
	})

	t.Run("invalid arguments are explicit validation failures without tool_called events", func(t *testing.T) {
		r := NewRegistry()
		if err := r.Register(NewFSWriteTool()); err != nil {
			t.Fatalf("register fs.write: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-fs-validation", r, []string{"fs.write"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		_, err = executor.Execute(context.Background(), Call{
			ID:   "call-invalid",
			Tool: "fs.write",
			Input: map[string]any{
				"content": "missing path",
			},
		})
		if err == nil {
			t.Fatal("expected validation error")
		}

		var vErr *ValidationError
		if !errors.As(err, &vErr) {
			t.Fatalf("expected ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != ValidationInvalidArgs {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if got := appender.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}
		if got := appender.countByType(trace.EventError); got != 1 {
			t.Fatalf("expected one validation error event, got %d", got)
		}
	})

	t.Run("fs.write requires content and fails before filesystem mutation", func(t *testing.T) {
		tmpDir := t.TempDir()
		filePath := filepath.Join(tmpDir, "existing.txt")
		if err := os.WriteFile(filePath, []byte("original content"), 0o644); err != nil {
			t.Fatalf("seed existing file: %v", err)
		}

		r := NewRegistry()
		if err := r.Register(NewFSWriteTool()); err != nil {
			t.Fatalf("register fs.write: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-fs-content-required", r, []string{"fs.write"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		_, err = executor.Execute(context.Background(), Call{
			ID:   "call-missing-content",
			Tool: "fs.write",
			Input: map[string]any{
				"path": filePath,
			},
		})
		if err == nil {
			t.Fatal("expected validation error")
		}

		var vErr *ValidationError
		if !errors.As(err, &vErr) {
			t.Fatalf("expected ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != ValidationInvalidArgs {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if got := appender.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}

		bytes, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("read existing file: %v", err)
		}
		if string(bytes) != "original content" {
			t.Fatalf("expected file content unchanged, got %q", string(bytes))
		}
	})
}

func asStringSlice(t *testing.T, value any) []string {
	t.Helper()

	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			s, ok := item.(string)
			if !ok {
				t.Fatalf("unexpected entry type in []any: %T", item)
			}
			out = append(out, s)
		}
		return out
	default:
		t.Fatalf("unexpected list output type: %T", value)
		return nil
	}
}
