package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

const (
	defaultShellTimeout = 2 * time.Minute
	maxShellTimeout     = 30 * time.Minute
	// How long a killed command's descendants may hold its output open before
	// the tool returns without them.
	shellDrainDeadline = 2 * time.Second
)

type shellInput struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

func shellTool(ws Workspace, env []string) tool.Tool {
	return tool.New("bash",
		"Run a shell command in the working directory and return its combined stdout and stderr. "+
			"Each call is a fresh shell: the working directory and variables do not carry over between calls. "+
			"The command is killed after the timeout (default 120 seconds).",
		tool.Schema{
			Properties: map[string]any{
				"command":         tool.String("The command to run."),
				"timeout_seconds": tool.Integer("Seconds to allow before the command is killed. Defaults to 120; at most 1800."),
			},
			Required: []string{"command"},
		},
		func(ctx context.Context, in shellInput) (string, error) {
			if in.Command == "" {
				return "", fmt.Errorf("command is required")
			}
			timeout := defaultShellTimeout
			if in.TimeoutSeconds > 0 {
				timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, maxShellTimeout)
			}
			return runShell(ctx, ws.Root, env, in.Command, timeout)
		})
}

func runShell(ctx context.Context, dir string, env []string, command string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, shellPath(), "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	// Its own process group, so a timeout takes the command's children with it
	// rather than leaving them writing to the workspace.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = shellDrainDeadline

	err := cmd.Run()
	output := truncateMiddle(out.String(), maxOutputBytes)
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return "", fmt.Errorf("%s\n\ncommand killed after %s", output, timeout)
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return output, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		// A failing command is information for the model, not a failed call.
		return fmt.Sprintf("%s\n\nexit code %d", output, exit.ExitCode()), nil
	}
	return "", err
}

func shellPath() string {
	if path, err := exec.LookPath("bash"); err == nil {
		return path
	}
	return "sh"
}
