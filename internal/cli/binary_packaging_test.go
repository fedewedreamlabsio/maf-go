package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"testing"

	"github.com/fedewedreamlabsio/maf-go/internal/store"
)

func TestLinuxAmd64BinaryPackagingSmoke(t *testing.T) {
	if stdruntime.GOOS != "linux" || stdruntime.GOARCH != "amd64" {
		t.Skipf("packaged linux/amd64 binary smoke requires linux/amd64 host; got %s/%s", stdruntime.GOOS, stdruntime.GOARCH)
	}

	repoRoot := findRepoRoot(t)
	builtBinary := filepath.Join(t.TempDir(), "maf")

	build := exec.Command("go", "build", "-o", builtBinary, "./cmd/maf")
	build.Dir = repoRoot
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build linux/amd64 maf binary: %v\n%s", err, strings.TrimSpace(string(output)))
	}

	info, err := os.Stat(builtBinary)
	if err != nil {
		t.Fatalf("stat built binary: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("expected single binary file, got directory %q", builtBinary)
	}

	cleanDir := t.TempDir()
	packagedBinary := filepath.Join(cleanDir, "maf")
	if err := copyFile(builtBinary, packagedBinary, 0o755); err != nil {
		t.Fatalf("copy binary into clean directory: %v", err)
	}

	helpChecks := []struct {
		args         []string
		wantContains string
	}{
		{args: []string{"--help"}, wantContains: "Usage: maf <command>"},
		{args: []string{"run", "--help"}, wantContains: "Usage: maf run --input <text> [flags]"},
		{args: []string{"replay", "--help"}, wantContains: "Usage: maf replay --run-id <id>"},
		{args: []string{"trace", "--help"}, wantContains: "Usage: maf trace --run-id <id>"},
	}

	for _, tc := range helpChecks {
		output, err := runPackagedBinary(packagedBinary, cleanDir, tc.args...)
		if err != nil {
			t.Fatalf("run packaged binary %v: %v", tc.args, err)
		}
		if !strings.Contains(output, tc.wantContains) {
			t.Fatalf("expected output for %v to contain %q, got %q", tc.args, tc.wantContains, output)
		}
	}

	runsRoot := filepath.Join(cleanDir, store.DefaultRunsRoot)
	if _, err := os.Stat(runsRoot); !os.IsNotExist(err) {
		t.Fatalf("expected help commands to avoid creating runs artifacts, stat err=%v", err)
	}

	provider := newScriptedResponsesServer(t,
		providerFinalResponse("resp-packaged-smoke", "packaged run output"),
	)

	runOutput, err := runPackagedBinaryWithEnv(packagedBinary, cleanDir, map[string]string{
		"OPENAI_API_KEY": "sk-test",
	},
		"run",
		"--input", "packaged binary smoke validation",
		"--base-url", provider.URL+"/v1",
	)
	if err != nil {
		t.Fatalf("run from packaged binary in clean directory: %v", err)
	}

	runID := parseRunIDFromRunOutput(t, runOutput)
	if !strings.Contains(runOutput, "packaged run output") {
		t.Fatalf("expected run output to include final answer, got %q", runOutput)
	}

	runPaths := store.RunPaths(runsRoot, runID)
	for _, path := range []string{runPaths.EventsJSONL, runPaths.StateJSON, runPaths.MetadataJSON} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected run artifact %q to exist: %v", path, err)
		}
	}

	provider.Close()

	traceOutput, err := runPackagedBinary(packagedBinary, cleanDir, "trace", "--run-id", runID)
	if err != nil {
		t.Fatalf("trace from packaged binary: %v", err)
	}
	for _, fragment := range []string{
		"Trace timeline for run_id " + runID,
		"run_started",
		"run_finished",
		"status=success",
		"final_output=\"packaged run output\"",
	} {
		if !strings.Contains(traceOutput, fragment) {
			t.Fatalf("expected trace output to contain %q, got %q", fragment, traceOutput)
		}
	}

	replayOutputRaw, err := runPackagedBinary(packagedBinary, cleanDir, "replay", "--run-id", runID)
	if err != nil {
		t.Fatalf("replay from packaged binary: %v", err)
	}

	var replay replayOutput
	if err := json.Unmarshal([]byte(replayOutputRaw), &replay); err != nil {
		t.Fatalf("decode packaged replay output JSON: %v (output=%q)", err, replayOutputRaw)
	}

	if replay.RunID != runID {
		t.Fatalf("unexpected replay run_id from packaged binary: got %q want %q", replay.RunID, runID)
	}
	if replay.Terminal.Status != "success" {
		t.Fatalf("unexpected replay terminal status from packaged binary: %#v", replay.Terminal)
	}
	if replay.FinalOutput != "packaged run output" {
		t.Fatalf("unexpected replay final output from packaged binary: %q", replay.FinalOutput)
	}
}

func TestCleanDirectoryBinaryFlow(t *testing.T) {
	if stdruntime.GOOS != "linux" || stdruntime.GOARCH != "amd64" {
		t.Skipf("clean-directory binary flow requires linux/amd64 host; got %s/%s", stdruntime.GOOS, stdruntime.GOARCH)
	}

	repoRoot := findRepoRoot(t)
	builtBinary := filepath.Join(t.TempDir(), "maf")

	build := exec.Command("go", "build", "-o", builtBinary, "./cmd/maf")
	build.Dir = repoRoot
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build linux/amd64 maf binary: %v\n%s", err, strings.TrimSpace(string(output)))
	}

	cleanDir := t.TempDir()
	packagedBinary := filepath.Join(cleanDir, "maf")
	if err := copyFile(builtBinary, packagedBinary, 0o755); err != nil {
		t.Fatalf("copy binary into clean directory: %v", err)
	}

	runsRoot := filepath.Join(cleanDir, store.DefaultRunsRoot)
	if _, err := os.Stat(runsRoot); !os.IsNotExist(err) {
		t.Fatalf("expected no artifacts before first run, stat err=%v", err)
	}

	provider := newScriptedResponsesServer(t,
		providerFinalResponse("resp-clean-dir", "clean-directory final output"),
	)

	runOutput, err := runPackagedBinaryWithEnv(packagedBinary, cleanDir, map[string]string{
		"OPENAI_API_KEY": "sk-test",
	},
		"run",
		"--input", "clean directory validation",
		"--base-url", provider.URL+"/v1",
		"--stream",
	)
	if err != nil {
		t.Fatalf("streamed run from packaged binary in clean directory: %v", err)
	}

	runID := parseRunIDFromRunOutput(t, runOutput)
	if !strings.Contains(runOutput, "clean-directory final output") {
		t.Fatalf("expected run output to include final answer, got %q", runOutput)
	}

	streamed, err := parseStreamedEvents(runOutput)
	if err != nil {
		t.Fatalf("parse streamed lifecycle events: %v", err)
	}
	if len(streamed) == 0 {
		t.Fatalf("expected streamed lifecycle events in run output, got %q", runOutput)
	}

	terminalCount := 0
	for index, event := range streamed {
		if !isTerminalStreamEvent(event) {
			continue
		}
		terminalCount++
		if index != len(streamed)-1 {
			t.Fatalf("expected terminal streamed event to be last, got index=%d of %d", index, len(streamed))
		}
	}
	if terminalCount != 1 {
		t.Fatalf("expected exactly one terminal streamed event, got %d", terminalCount)
	}

	runPaths := store.RunPaths(runsRoot, runID)
	for _, path := range []string{runPaths.EventsJSONL, runPaths.StateJSON, runPaths.MetadataJSON} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected run artifact %q to exist: %v", path, err)
		}
	}

	metadataRaw, err := os.ReadFile(runPaths.MetadataJSON)
	if err != nil {
		t.Fatalf("read metadata from clean-directory run: %v", err)
	}
	if strings.Contains(string(metadataRaw), "sk-test") {
		t.Fatalf("expected no secret values in persisted metadata, got %q", string(metadataRaw))
	}

	if _, err := os.Stat(filepath.Join(cleanDir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("expected no checked-in-style secret/config file to be required or generated, stat err=%v", err)
	}

	provider.Close()

	traceOutput, err := runPackagedBinary(packagedBinary, cleanDir, "trace", "--run-id", runID)
	if err != nil {
		t.Fatalf("trace from packaged binary in clean directory: %v", err)
	}

	for _, fragment := range []string{
		"Trace timeline for run_id " + runID,
		"run_started",
		"run_finished",
		"status=success",
		"final_output=\"clean-directory final output\"",
	} {
		if !strings.Contains(traceOutput, fragment) {
			t.Fatalf("expected trace output to contain %q, got %q", fragment, traceOutput)
		}
	}

	replayOutputRaw, err := runPackagedBinary(packagedBinary, cleanDir, "replay", "--run-id", runID)
	if err != nil {
		t.Fatalf("replay from packaged binary in clean directory: %v", err)
	}

	var replay replayOutput
	if err := json.Unmarshal([]byte(replayOutputRaw), &replay); err != nil {
		t.Fatalf("decode clean-directory replay output JSON: %v (output=%q)", err, replayOutputRaw)
	}

	if replay.RunID != runID {
		t.Fatalf("unexpected replay run_id from packaged binary: got %q want %q", replay.RunID, runID)
	}
	if replay.Terminal.Status != "success" {
		t.Fatalf("unexpected replay terminal status from packaged binary: %#v", replay.Terminal)
	}
	if replay.FinalOutput != "clean-directory final output" {
		t.Fatalf("unexpected replay final output from packaged binary: %q", replay.FinalOutput)
	}
}

func findRepoRoot(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("unable to find repository root with go.mod from %q", wd)
		}
		dir = parent
	}
}

func runPackagedBinary(binaryPath, workingDir string, args ...string) (string, error) {
	return runPackagedBinaryWithEnv(binaryPath, workingDir, nil, args...)
}

func runPackagedBinaryWithEnv(binaryPath, workingDir string, env map[string]string, args ...string) (string, error) {
	cmd := exec.Command(binaryPath, args...)
	cmd.Dir = workingDir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), mapToEnv(env)...)
	}
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if err != nil {
		return trimmed, fmt.Errorf("command %q %v failed: %w; output=%q", binaryPath, args, err, trimmed)
	}

	return trimmed, nil
}

func mapToEnv(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}

	env := make([]string, 0, len(values))
	for key, value := range values {
		env = append(env, fmt.Sprintf("%s=%s", key, value))
	}

	return env
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}

	if err := out.Close(); err != nil {
		return err
	}

	return nil
}
