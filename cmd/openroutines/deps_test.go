package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The supervisor holds the master key and the deploy key, and Go runs the
// start-up code of every package a binary links. The model and MCP libraries
// therefore belong to openroutines-harness alone; this binary may share only
// the dependency-free contract package with it.
func TestSupervisorBinaryLinksNoHarnessCode(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	const harness = "github.com/steadyspacecorp/openroutines/internal/harness"
	for dep := range strings.FieldsSeq(string(out)) {
		switch {
		case dep == harness+"/contract":
		case dep == harness || strings.HasPrefix(dep, harness+"/"):
			t.Errorf("the supervisor binary links %s -- only %s/contract may cross into it", dep, harness)
		case strings.HasPrefix(dep, "charm.land/"), strings.HasPrefix(dep, "github.com/modelcontextprotocol/"):
			t.Errorf("the supervisor binary links %s, a harness-only library", dep)
		}
	}
}
