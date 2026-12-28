package runner

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/mode"
	"github.com/steadyspacecorp/openroutines/internal/sandbox"
)

type attemptRuntime interface {
	run(argsPi []string) (*exec.Cmd, error)
	kill(cmd *exec.Cmd, done chan error, log *slog.Logger)
	reap(cmd *exec.Cmd)
}

func (p *PreparedAttempt) runtime() (attemptRuntime, error) {
	currentMode := mode.Current()
	switch currentMode {
	case mode.DeployedContainer:
		if _, err := exec.LookPath("pi"); err != nil {
			return nil, fmt.Errorf("pi not found in PATH (native mode) -- install it: https://pi.dev")
		}
		return sandboxedRuntime{
			workspace: p.workspace.root,
			tempDir:   p.tempDir,
			env:       p.env,
		}, nil
	case mode.LocalNative:
		if _, err := exec.LookPath("pi"); err != nil {
			return nil, fmt.Errorf("pi not found in PATH (native mode) -- install it: https://pi.dev")
		}
		return nativeRuntime{workspace: p.workspace.root, tempDir: p.tempDir, env: p.env}, nil
	case mode.LocalContainer:
		if _, err := exec.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("docker is required to run routines -- the model process executes in a container (see README prerequisites); contributors with pi installed locally can set OPENROUTINES_NATIVE=1")
		}
		memory, err := rehearsalMemory(p.rehearse)
		if err != nil {
			return nil, err
		}
		image := runtimeImageTag(p.agentDir)
		if err := ensureRuntimeImage(p.agentDir, image); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(p.workspace.root, attemptHomeName, ".local", "share"), 0o755); err != nil {
			return nil, err
		}
		// A bind mount preserves host ownership, while the runtime image uses
		// uid 10001. This tree is disposable and contains no stored secrets.
		if err := makeWorldWritable(p.workspace.root); err != nil {
			return nil, err
		}
		return containerRuntime{
			workspace: p.workspace.root,
			image:     image,
			memory:    memory,
			name:      "openroutines-" + p.attempt.RunID,
			env:       p.env,
		}, nil
	}
	return nil, fmt.Errorf("unsupported deployment mode %d", currentMode)
}

func makeWorldWritable(root string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return os.Chmod(path, 0o777)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			return os.Chmod(path, info.Mode().Perm()|0o666)
		}
		return nil
	})
}

type sandboxedRuntime struct {
	processGroup
	workspace string
	tempDir   string
	env       []string
}

func (h sandboxedRuntime) home() string { return filepath.Join(h.workspace, attemptHomeName) }

func (h sandboxedRuntime) dataHome() string { return filepath.Join(h.home(), ".local", "share") }

func (h sandboxedRuntime) command(argsPi []string) (*exec.Cmd, error) {
	cmd := exec.Command("pi", argsPi...)
	if !sandbox.Disabled() {
		var err error
		if cmd, err = sandbox.Command(h.workspace, append([]string{"pi"}, argsPi...)...); err != nil {
			return nil, err
		}
	}
	cmd.Dir = h.workspace
	// A session, not merely a process group: without one a sandboxed process can
	// push characters into the controlling terminal's input queue with TIOCSTI
	// and run commands outside the sandbox (CVE-2017-5226). A session leader
	// leads a process group too, so the post-run sweep still has one to kill.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, nil
}

func (h sandboxedRuntime) run(argsPi []string) (*exec.Cmd, error) {
	cmd, err := h.command(argsPi)
	if err != nil {
		return nil, err
	}
	cmd.Env = slices.Concat(h.env, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + h.home(),
		"XDG_DATA_HOME=" + h.dataHome(),
		"XDG_CONFIG_HOME=" + filepath.Join(h.home(), ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(h.home(), ".cache"),
		"TMPDIR=" + h.tempDir,
	})
	return cmd, nil
}

func (h sandboxedRuntime) reap(cmd *exec.Cmd) {
	if !sandbox.Provides().CollapsesTree {
		reapGroup(cmd)
	}
}

type nativeRuntime struct {
	processGroup
	workspace string
	tempDir   string
	env       []string
}

func (n nativeRuntime) run(argsPi []string) (*exec.Cmd, error) {
	cmd := exec.Command("pi", argsPi...)
	cmd.Env = slices.Concat(n.env, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(n.workspace, attemptHomeName),
		"TMPDIR=" + n.tempDir,
	})
	cmd.Dir = n.workspace
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

type containerRuntime struct {
	workspace string
	memory    string
	image     string
	name      string
	env       []string
}

func (c containerRuntime) run(argsPi []string) (*exec.Cmd, error) {
	args := []string{
		"run", "--rm", "--init", "-i",
		"--name", c.name,
	}
	args = append(args, c.workspaceArgs()...)
	for _, kv := range c.env {
		name, _, _ := strings.Cut(kv, "=")
		args = append(args, "-e", name)
	}
	args = append(args, c.image, "pi")
	args = append(args, argsPi...)
	cmd := exec.Command("docker", args...)
	// Pass secret values by environment name so they never appear in docker argv (world-readable via ps).
	cmd.Env = append(dockerEnv(), c.env...)
	return cmd, nil
}

func (c containerRuntime) workspaceArgs() []string {
	args := []string{
		"-v", c.workspace + ":/work",
		"-w", "/work",
		"-e", "HOME=/work/" + attemptHomeName,
		"-e", "XDG_DATA_HOME=/work/" + attemptHomeName + "/.local/share",
		"-e", "TMPDIR=/work/.runtmp",
	}
	if c.memory != "" {
		args = append(args, "--memory", c.memory, "--memory-swap", c.memory)
	}
	return args
}

func (c containerRuntime) kill(cmd *exec.Cmd, done chan error, log *slog.Logger) {
	stopContainer(c.name)
	killClient(cmd, containerExitGrace, done, log)
}

func (c containerRuntime) reap(*exec.Cmd) {}

type processGroup struct{}

func (processGroup) kill(cmd *exec.Cmd, done chan error, log *slog.Logger) {
	killGroup(cmd, 10*time.Second, done, log)
}

func (processGroup) reap(cmd *exec.Cmd) { reapGroup(cmd) }

type tailBuffer struct {
	buf []byte
}

const stderrTailCap = 8 << 10

func (t *tailBuffer) Write(p []byte) (int, error) {
	// Keep only the bounded diagnostic tail so untrusted stderr cannot exhaust memory.
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - stderrTailCap; n > 0 {
		t.buf = append(t.buf[:0], t.buf[n:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }
