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

// The model process: a separate binary, so the model and MCP libraries it
// links never load into the supervisor.
const harnessBinary = "openroutines-harness"

// attemptRuntime is how the harness is started and stopped for one attempt;
// what it is told to do is in the spec staged in the workspace.
type attemptRuntime interface {
	run() (*exec.Cmd, error)
	kill(cmd *exec.Cmd, done chan error, log *slog.Logger)
	reap(cmd *exec.Cmd)
}

func (p *PreparedAttempt) runtime() (attemptRuntime, error) {
	currentMode := mode.Current()
	switch currentMode {
	case mode.DeployedContainer:
		harness, err := harnessPath()
		if err != nil {
			return nil, err
		}
		return sandboxedRuntime{harness: harness, workspace: p.workspace.root, tempDir: p.tempDir, env: p.env}, nil
	case mode.LocalNative:
		harness, err := harnessPath()
		if err != nil {
			return nil, err
		}
		return nativeRuntime{harness: harness, workspace: p.workspace.root, tempDir: p.tempDir, env: p.env}, nil
	case mode.LocalContainer:
		if _, err := exec.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("docker is required to run routines -- the model process executes in a container (see README prerequisites); contributors with %s installed locally can set OPENROUTINES_NATIVE=1", harnessBinary)
		}
		image := runtimeImageTag(p.agentDir)
		if err := ensureRuntimeImage(p.agentDir, image); err != nil {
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
			name:      "openroutines-" + p.attempt.RunID,
			env:       p.env,
		}, nil
	}
	return nil, fmt.Errorf("unsupported deployment mode %d", currentMode)
}

// harnessPath prefers the harness installed beside this binary: the two are
// released together and must match.
func harnessPath() (string, error) {
	if self, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(self), harnessBinary)
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() {
			return sibling, nil
		}
	}
	path, err := exec.LookPath(harnessBinary)
	if err != nil {
		return "", fmt.Errorf("%s not found beside openroutines or in PATH -- it ships with openroutines; reinstall (curl -fsSL https://get.openroutines.dev/install.sh | bash)", harnessBinary)
	}
	return path, nil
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
	harness   string
	workspace string
	tempDir   string
	env       []string
}

func (h sandboxedRuntime) home() string { return filepath.Join(h.workspace, attemptHomeName) }

func (h sandboxedRuntime) run() (*exec.Cmd, error) {
	cmd := exec.Command(h.harness)
	if !sandbox.Disabled() {
		var err error
		if cmd, err = sandbox.Command(h.workspace, h.harness); err != nil {
			return nil, err
		}
	}
	cmd.Dir = h.workspace
	// A session, not merely a process group: without one a sandboxed process can
	// push characters into the controlling terminal's input queue with TIOCSTI
	// and run commands outside the sandbox (CVE-2017-5226). A session leader
	// leads a process group too, so the post-run sweep still has one to kill.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = slices.Concat(h.env, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + h.home(),
		"XDG_DATA_HOME=" + filepath.Join(h.home(), ".local", "share"),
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
	harness   string
	workspace string
	tempDir   string
	env       []string
}

func (n nativeRuntime) run() (*exec.Cmd, error) {
	cmd := exec.Command(n.harness)
	cmd.Env = slices.Concat(n.env, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + n.tempDir,
	})
	cmd.Dir = n.workspace
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

type containerRuntime struct {
	workspace string
	image     string
	name      string
	env       []string
}

func (c containerRuntime) run() (*exec.Cmd, error) {
	args := []string{
		"run", "--rm", "--init",
		"--name", c.name,
		"-v", c.workspace + ":/work",
		"-w", "/work",
		"-e", "HOME=/work/" + attemptHomeName,
		"-e", "XDG_DATA_HOME=/work/" + attemptHomeName + "/.local/share",
		"-e", "TMPDIR=/work/.runtmp",
	}
	for _, kv := range c.env {
		name, _, _ := strings.Cut(kv, "=")
		args = append(args, "-e", name)
	}
	args = append(args, c.image, harnessBinary)
	cmd := exec.Command("docker", args...)
	// Pass secret values by environment name so they never appear in docker argv (world-readable via ps).
	cmd.Env = append(os.Environ(), c.env...)
	return cmd, nil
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
