package runner

import (
	"os"
	"path/filepath"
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

// fakeHarness puts a shell script on PATH in place of the model process. It
// leaves the record of a run that finished cleanly unless the script writes
// its own.
func fakeHarness(t *testing.T, script string) {
	t.Helper()
	fakeBin(t, harnessBinary, "#!/bin/sh\nprintf '{\"finish\":\"stop\"}' > .harness/record.json\n"+script)
}

func TestLocalContainerCanWriteTheWholeWorkspace(t *testing.T) {
	workspace := t.TempDir()
	paths := []string{
		workspace,
		filepath.Join(workspace, "openroutines.yml"),
		filepath.Join(workspace, ".harness"),
		filepath.Join(workspace, ".harness", "record.json"),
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
