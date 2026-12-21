package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type shellExecInput struct {
	Command   string   `json:"command"`
	Args      []string `json:"args,omitempty"`
	TimeoutMS int      `json:"timeout_ms,omitempty"`
}

func NewShellExecTool() Tool {
	return NewTypedTool("shell.exec", invokeShellExec, validateShellExecInput)
}

func validateShellExecInput(input shellExecInput) error {
	if strings.TrimSpace(input.Command) == "" {
		return fmt.Errorf("command is required")
	}

	if input.TimeoutMS < 0 {
		return fmt.Errorf("timeout_ms must be >= 0")
	}

	return nil
}

func invokeShellExec(ctx context.Context, input shellExecInput) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	runCtx := ctx
	cancel := func() {}
	if input.TimeoutMS > 0 {
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(input.TimeoutMS)*time.Millisecond)
	}
	defer cancel()

	cmd := exec.Command(strings.TrimSpace(input.Command), input.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start command: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		return buildShellExecOutput(stdout.String(), stderr.String(), err)
	case <-runCtx.Done():
		killProcessGroup(cmd.Process.Pid)
		<-waitCh

		if errors.Is(runCtx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, NewClassifiedError("timeout", fmt.Errorf("command timed out"))
		}

		return nil, NewClassifiedError("cancellation", fmt.Errorf("command canceled"))
	}
}

func buildShellExecOutput(stdout, stderr string, err error) (map[string]any, error) {
	exitStatus := 0

	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, fmt.Errorf("wait command: %w", err)
		}

		if exitErr.ProcessState != nil {
			exitStatus = exitErr.ProcessState.ExitCode()
		}
	}

	return map[string]any{
		"stdout":      stdout,
		"stderr":      stderr,
		"exit_status": exitStatus,
	}, nil
}

func killProcessGroup(pid int) {
	if pid <= 0 {
		return
	}

	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return
	}

	_ = syscall.Kill(pid, syscall.SIGKILL)
}
