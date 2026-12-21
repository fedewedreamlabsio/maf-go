package store

import "path/filepath"

const DefaultRunsRoot = "runs"

type Paths struct {
	RootDir      string
	RunDir       string
	EventsJSONL  string
	StateJSON    string
	MetadataJSON string
}

func RunPaths(rootDir, runID string) Paths {
	if rootDir == "" {
		rootDir = DefaultRunsRoot
	}

	runDir := filepath.Join(rootDir, runID)

	return Paths{
		RootDir:      rootDir,
		RunDir:       runDir,
		EventsJSONL:  filepath.Join(runDir, "events.jsonl"),
		StateJSON:    filepath.Join(runDir, "state.json"),
		MetadataJSON: filepath.Join(runDir, "metadata.json"),
	}
}
