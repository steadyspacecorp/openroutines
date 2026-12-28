package runner

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/routine"
	"github.com/steadyspacecorp/openroutines/internal/run"
)

func TestRehearsalMemory(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", "2048m"}, {"768", "768m"}, {"0", ""}, {"-1", ""}, {"5", ""}, {"1024 --privileged", ""}, {"1g", ""},
	} {
		t.Setenv("OPENROUTINES_REHEARSAL_MEMORY_MB", tc.env)
		if memory, err := rehearsalMemory(false); err != nil || memory != "" {
			t.Fatal("regular run affected by rehearsal setting")
		}
		memory, err := rehearsalMemory(true)
		if memory != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("setting %q: got %q, %v", tc.env, memory, err)
		}
		if err != nil {
			continue
		}
		c := containerRuntime{memory: memory, name: "test"}
		cmd, err := c.run(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{cmd.Args, c.workspaceArgs()} {
			for _, key := range []string{"--memory", "--memory-swap"} {
				i := slices.Index(args, key)
				if i < 0 || i+1 >= len(args) || args[i+1] != memory {
					t.Fatalf("missing %s %s in %v", key, memory, args)
				}
			}
		}
	}
}

func TestDockerResources(t *testing.T) {
	t.Setenv("OPENROUTINES_MASTER_KEY", "do-not-pass")
	fakeBin(t, "docker", `#!/bin/sh
[ -z "$OPENROUTINES_MASTER_KEY" ] || exit 1
case "$1" in
 exec) printf 'memory 1048576\nswap 0\nusage_usec 17401\n' ;;
 events) printf 'openroutines-test\n' ;;
esac
`)
	for _, tc := range []struct {
		name    string
		outcome Outcome
		want    string
	}{
		{"openroutines-test", Timeout, "container"},
		{"openroutines-test", Crashed, "container"},
		{"openroutines-other", Crashed, ""},
		{"openroutines-test", Canceled, ""},
		{"openroutines-test", Completed, ""},
	} {
		m := newResourceMonitor(containerRuntime{name: tc.name})
		m.sampleDocker(context.Background())
		result := &AttemptResult{Outcome: tc.outcome, ExitCode: 137}
		m.finish(nil, time.Now(), result)
		result.addMemoryHint()
		if result.Outcome != tc.outcome || (result.Hint != "") != (tc.want != "") {
			t.Fatalf("%+v", result)
		}
		records := run.ParseRecords([]byte(recordJSON(&routine.Routine{Name: "test"}, Attempt{}, result)))
		u := records[0].Resources
		if u == nil || u.PeakMemoryBytes != 1048576 || u.PeakSwapBytes == nil || *u.PeakSwapBytes != 0 || u.CPUMS != 17 || u.OOM != tc.want {
			t.Fatalf("resources = %+v, want %q", u, tc.want)
		}
	}
}

func TestResourceEvidence(t *testing.T) {
	m := newResourceMonitor(containerRuntime{name: "test"})
	m.recordMemory(123, -1)
	if m.usage.PeakSwapBytes != nil {
		t.Fatal("missing swap reported as zero")
	}
	m.recordMemory(456, 5)
	m.recordMemory(1, 1)
	if m.usage.PeakMemoryBytes != 456 || *m.usage.PeakSwapBytes != 5 {
		t.Fatal(m.usage)
	}
	if procValue("Name:\tpython\nPPid:\t321\nVmRSS:\t100 kB\n", "PPid") != 321 {
		t.Fatal("wrong parent PID")
	}
	if counter("a 1\noom_kill 21\n", "oom_kill") != 21 || counter("oom_kill -\n", "oom_kill") != -1 {
		t.Fatal("invalid counter")
	}
	result := AttemptResult{Resources: &run.Resources{OOM: "system"}, Outcome: Crashed, Hint: "prior hint"}
	result.addMemoryHint()
	if !strings.Contains(result.Hint, "victim unknown") || !strings.Contains(result.Hint, "prior hint") {
		t.Fatal(result.Hint)
	}
}

func TestProcessResources(t *testing.T) {
	cmd := exec.Command("sleep", "0.15")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	m := newResourceMonitor(nativeRuntime{})
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := m.watch(cmd.Process.Pid)
	if runtime.GOOS == "linux" {
		time.Sleep(20 * time.Millisecond)
		sample := resourceMonitor{}
		sample.sampleTree(cmd.Process.Pid)
		if sample.usage.PeakMemoryBytes == 0 || sample.usage.PeakSwapBytes == nil {
			t.Errorf("group = %+v", sample.usage)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	stop()
	result := &AttemptResult{Outcome: Completed}
	m.finish(cmd.ProcessState, start, result)
	if result.Resources == nil || result.Resources.PeakMemoryBytes <= 0 {
		t.Fatal(result.Resources)
	}
}

func TestSampleNestedSession(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux procfs")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires python3")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-c", `
import os,sys
if os.fork():
    os.wait()
else:
    os.setsid()
    data=bytearray(24*1024*1024)
    print("ready",flush=True)
    sys.stdin.read(1)
`)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = cmd.Wait() }()
	buf := make([]byte, 1)
	if _, err := out.Read(buf); err != nil {
		t.Fatal(err)
	}
	m := resourceMonitor{}
	m.sampleTree(cmd.Process.Pid)
	if m.usage.PeakMemoryBytes < 24<<20 {
		t.Fatalf("missing child session: %+v", m.usage)
	}
}

func TestDockerOOMIntegration(t *testing.T) {
	image := os.Getenv("OPENROUTINES_TEST_RUNTIME_IMAGE")
	if image == "" {
		t.Skip("set OPENROUTINES_TEST_RUNTIME_IMAGE to a local runtime image")
	}
	name := "openroutines-" + run.NewID()
	c := containerRuntime{name: name, memory: "64m"}
	m := newResourceMonitor(c)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "--pull", "never", "--rm", "--name", name, "--network", "none", "--memory", c.memory, "--memory-swap", c.memory, image, "python3", "-c", "import time; time.sleep(2.5); a=bytearray(100*1024*1024)")
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := m.watch(cmd.Process.Pid)
	err := cmd.Wait()
	stop()
	if err == nil || cmd.ProcessState.ExitCode() != 137 {
		t.Fatalf("expected controlled OOM, got %v", err)
	}
	r := &AttemptResult{Outcome: Crashed, ExitCode: 137}
	m.finish(cmd.ProcessState, start, r)
	if r.Resources == nil || r.Resources.OOM != "container" || r.Resources.PeakMemoryBytes == 0 || r.Resources.CPUMS <= 0 {
		t.Fatalf("resources: %+v", r.Resources)
	}
	t.Log(FormatResources(r.Resources))
}
