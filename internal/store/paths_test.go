package store

import "testing"

func TestRunPathsDefaultsRoot(t *testing.T) {
	paths := RunPaths("", "run-123")
	if paths.RootDir != DefaultRunsRoot {
		t.Fatalf("expected root %q, got %q", DefaultRunsRoot, paths.RootDir)
	}
	if paths.RunDir == "" || paths.EventsJSONL == "" || paths.StateJSON == "" || paths.MetadataJSON == "" {
		t.Fatalf("expected non-empty paths, got %+v", paths)
	}
}
