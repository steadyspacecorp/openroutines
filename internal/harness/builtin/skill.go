package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/harness/tool"
)

type skillInput struct {
	Name string `json:"name"`
}

// The granted skills are listed in the tool's description, so the model knows
// what it can load without a call; a skill's instructions cost context only
// once it is actually loaded.
func skillTool(ws Workspace, skills []contract.Skill) tool.Tool {
	var description strings.Builder
	description.WriteString("Load a skill: instructions, and often scripts, for a specific kind of task. " +
		"Load one before starting work it covers. Available skills:\n")
	granted := map[string]bool{}
	for _, s := range skills {
		granted[s.Name] = true
		fmt.Fprintf(&description, "- %s: %s\n", s.Name, s.Description)
	}
	return tool.New("skill", description.String(),
		tool.Schema{
			Properties: map[string]any{"name": tool.String("The name of the skill to load.")},
			Required:   []string{"name"},
		},
		func(_ context.Context, in skillInput) (string, error) {
			if !granted[in.Name] {
				return "", fmt.Errorf("no skill named %q is available to this routine", in.Name)
			}
			dir := filepath.Join(contract.SkillsDir, in.Name)
			raw, err := os.ReadFile(filepath.Join(ws.Root, dir, "SKILL.md"))
			if err != nil {
				return "", describe(err)
			}
			return fmt.Sprintf("Skill directory: %s (paths in these instructions are relative to it)\n\n%s", filepath.ToSlash(dir), raw), nil
		})
}
