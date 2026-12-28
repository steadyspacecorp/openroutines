package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/run"
)

type resourceMonitor struct {
	usage     run.Resources
	container string
	oomBefore int64
}

func newResourceMonitor(rt attemptRuntime) *resourceMonitor {
	m := &resourceMonitor{}
	if c, ok := rt.(containerRuntime); ok {
		m.container = c.name
		m.usage.Source = "docker"
	} else {
		m.usage.Source = "process"
		m.oomBefore = systemOOMKills()
	}
	return m
}

func (m *resourceMonitor) watch(pid int) func() {
	if m.container == "" && runtime.GOOS != "linux" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if m.container != "" {
					m.sampleDocker(ctx)
					timer.Reset(5 * time.Second)
				} else {
					m.sampleTree(pid)
					timer.Reset(time.Second)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-stopped
	}
}

func (m *resourceMonitor) finish(state *os.ProcessState, started time.Time, result *AttemptResult) {
	u := &m.usage
	if m.container != "" {
		if result.Outcome != Completed && result.Outcome != Canceled && m.dockerOOM(started) {
			u.OOM = "container"
		}
	} else {
		u.CPUMS = (state.UserTime() + state.SystemTime()).Milliseconds()
		if usage, ok := state.SysUsage().(*syscall.Rusage); ok {
			peak := usage.Maxrss
			if runtime.GOOS != "darwin" {
				peak *= 1024
			}
			u.PeakMemoryBytes = max(u.PeakMemoryBytes, peak)
		}
		// An OOM counter is shared by every run on the machine. Even a
		// simultaneous SIGKILL cannot identify the kernel's victim.
		if m.oomBefore >= 0 && systemOOMKills() > m.oomBefore {
			u.OOM = "system"
		}
	}
	if u.PeakMemoryBytes > 0 || u.CPUMS > 0 || u.OOM != "" {
		result.Resources = u
	}
}

func (r *AttemptResult) addMemoryHint() {
	if r.Resources == nil || (r.Outcome != Crashed && r.Outcome != Timeout) {
		return
	}
	switch r.Resources.OOM {
	case "container":
		r.Hint = "Docker reported an out-of-memory kill in this attempt's container"
	case "system":
		r.Hint = strings.TrimSpace(r.Hint + " The host recorded an out-of-memory kill during this attempt (victim unknown).")
	}
}

func FormatResources(u *run.Resources) string {
	parts := []string{u.Source}
	if u.PeakMemoryBytes > 0 {
		parts = append(parts, fmt.Sprintf("observed peak memory %.1f MiB", float64(u.PeakMemoryBytes)/(1<<20)))
	}
	if u.PeakSwapBytes != nil {
		parts = append(parts, fmt.Sprintf("observed peak swap %.1f MiB", float64(*u.PeakSwapBytes)/(1<<20)))
	}
	if u.CPUMS > 0 {
		parts = append(parts, fmt.Sprintf("CPU %d ms", u.CPUMS))
	}
	if u.OOM != "" {
		parts = append(parts, "OOM observed in "+u.OOM)
	}
	return strings.Join(parts, " · ")
}

func (m *resourceMonitor) recordMemory(memory, swap int64) {
	m.usage.PeakMemoryBytes = max(m.usage.PeakMemoryBytes, memory)
	if swap >= 0 && (m.usage.PeakSwapBytes == nil || swap > *m.usage.PeakSwapBytes) {
		m.usage.PeakSwapBytes = &swap
	}
}

func counter(data, name string) int64 {
	for line := range strings.SplitSeq(data, "\n") {
		if strings.HasPrefix(line, name+" ") {
			if v, err := strconv.ParseInt(strings.TrimSpace(line[len(name):]), 10, 64); err == nil {
				return v
			}
		}
	}
	return -1
}

func systemOOMKills() int64 {
	data, err := os.ReadFile("/proc/vmstat")
	if err != nil {
		return -1
	}
	return counter(string(data), "oom_kill")
}

// Bubblewrap starts the model in a new session. Following parent PIDs
// includes that subtree without charging concurrent attempts to each other.
func (m *resourceMonitor) sampleTree(root int) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	type process struct{ pid, rss, swap int64 }
	children := make(map[int64][]process)
	rootPID := int64(root)
	queue := []process{}
	for _, e := range entries {
		pid, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/status")
		if err != nil {
			continue
		}
		status := string(raw)
		p := process{pid, procValue(status, "VmRSS"), procValue(status, "VmSwap")}
		if pid == rootPID {
			queue = append(queue, p)
		} else {
			parent := procValue(status, "PPid")
			children[parent] = append(children[parent], p)
		}
	}
	var rss, swap int64
	found := false
	for len(queue) > 0 {
		p := queue[0]
		queue = append(queue[1:], children[p.pid]...)
		rss += max(0, p.rss)
		if p.swap >= 0 {
			found = true
			swap += p.swap
		}
	}
	if !found {
		swap = -1
	}
	m.recordMemory(rss*1024, swap*1024)
}

func procValue(status, key string) int64 {
	_, tail, ok := strings.Cut(status, "\n"+key+":")
	if ok {
		line, _, _ := strings.Cut(tail, "\n")
		if fields := strings.Fields(line); len(fields) > 0 {
			if v, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
				return v
			}
		}
	}
	return -1
}

func dockerEnv() []string {
	env := make([]string, 0, 9)
	for _, key := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "SSH_AUTH_SOCK", "XDG_RUNTIME_DIR"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	return env
}

func dockerProbe(ctx context.Context, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = dockerEnv()
	cmd.WaitDelay = time.Second
	var out tailBuffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return ""
	}
	return out.String()
}

func (m *resourceMonitor) sampleDocker(ctx context.Context) {
	raw := dockerProbe(ctx, "exec", m.container, "/bin/sh", "-c", `cd /sys/fs/cgroup || exit 1
echo memory "$(cat memory.peak 2>/dev/null || cat memory.current)"
echo swap "$(cat memory.swap.peak 2>/dev/null || cat memory.swap.current)"
cat cpu.stat`)
	m.recordMemory(counter(raw, "memory"), counter(raw, "swap"))
	m.usage.CPUMS = max(m.usage.CPUMS, counter(raw, "usage_usec")/1000)
}

// The container is auto-removed on exit, but the daemon retains recent OOM events.
func (m *resourceMonitor) dockerOOM(started time.Time) bool {
	out := dockerProbe(context.Background(), "events", "--since", started.UTC().Format(time.RFC3339Nano),
		"--until", time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano),
		"--filter", "type=container", "--filter", "event=oom", "--filter", "container="+m.container,
		"--format", "{{.Actor.Attributes.name}}")
	return strings.Contains("\n"+out+"\n", "\n"+m.container+"\n")
}
