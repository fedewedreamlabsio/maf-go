package cli

import (
	"context"
	"fmt"
	"io"
)

func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return executeWithDeps(ctx, args, stdout, stderr, defaultRunDeps())
}

func executeWithDeps(ctx context.Context, args []string, stdout, stderr io.Writer, deps runDeps) error {
	if ctx == nil {
		ctx = context.Background()
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printUsage(stdout)
		return nil
	}

	switch args[0] {
	case "run":
		return executeRun(ctx, args[1:], stdout, deps)
	case "replay":
		return executeReplay(args[1:], stdout, deps)
	case "trace":
		return executeTrace(args[1:], stdout, deps)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(out io.Writer) {
	_, _ = fmt.Fprintln(out, "Usage: maf <command>")
	_, _ = fmt.Fprintln(out, "")
	_, _ = fmt.Fprintln(out, "Commands:")
	_, _ = fmt.Fprintln(out, "  run      execute an agent run")
	_, _ = fmt.Fprintln(out, "  replay   replay a prior run")
	_, _ = fmt.Fprintln(out, "  trace    render run trace output")
}
