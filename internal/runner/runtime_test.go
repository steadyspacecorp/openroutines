package runner

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func fakeBin(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestLocalContainerCanWriteTheWholeWorkspace(t *testing.T) {
	workspace := t.TempDir()
	paths := []string{
		workspace,
		filepath.Join(workspace, "pi.json"),
		filepath.Join(workspace, ".pi"),
		filepath.Join(workspace, ".pi", "agents", "routine.md"),
	}
	if err := os.MkdirAll(filepath.Dir(paths[3]), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{paths[1], paths[3]} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := makeWorldWritable(workspace); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o222 != 0o222 {
			t.Errorf("%s mode = %o, want writable by the container uid", path, info.Mode().Perm())
		}
	}
}

func TestPiRuntimeBoundaries(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("OPENROUTINES_DISABLE_SANDBOX", "1")
	t.Setenv("OPENROUTINES_MASTER_KEY", "never")
	for _, rt := range []attemptRuntime{
		nativeRuntime{workspace: ws, env: []string{"GRANTED=value"}},
		sandboxedRuntime{workspace: ws, env: []string{"GRANTED=value"}},
	} {
		cmd, err := rt.run([]string{"--mode", "json"})
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Args[0] != "pi" || cmd.Dir != ws || !slices.Contains(cmd.Env, "GRANTED=value") || !slices.Contains(cmd.Env, "HOME="+filepath.Join(ws, attemptHomeName)) || slices.Contains(cmd.Env, "OPENROUTINES_MASTER_KEY=never") {
			t.Fatal("invalid Pi environment")
		}
	}
	cmd, err := containerRuntime{workspace: ws, image: "test", env: []string{"GRANTED=value"}}.run([]string{"--mode", "json"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-i", "pi", "GRANTED", "HOME=/work/.home"} {
		if !slices.Contains(cmd.Args, want) {
			t.Fatal(cmd.Args)
		}
	}
	if slices.Contains(cmd.Env, "OPENROUTINES_MASTER_KEY=never") {
		t.Fatal("docker inherited the master key")
	}
	if slices.Contains(cmd.Args, "GRANTED=value") {
		t.Fatal("credential in argv")
	}
}
