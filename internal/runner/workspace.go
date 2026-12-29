package runner

import (
	_ "embed"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/steadyspacecorp/openroutines/internal/config"
	"github.com/steadyspacecorp/openroutines/internal/filetree"
	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/knowledge"
	"github.com/steadyspacecorp/openroutines/internal/logging"
	"github.com/steadyspacecorp/openroutines/internal/routine"
	"github.com/steadyspacecorp/openroutines/internal/skill"
)

func buildWorkspace(dir, workspace, name string) error {
	// Copy an allow-list; a deny-list once exposed the encrypted credential store.
	configName := filepath.Base(config.Path(dir))
	if raw, err := os.ReadFile(filepath.Join(dir, configName)); err == nil {
		if err := os.WriteFile(filepath.Join(workspace, configName), raw, 0o644); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	routines, errs := routine.LoadAgent(dir)
	for _, err := range errs {
		if routine.Concerns(err, name) {
			return err
		}
	}
	for _, r := range routines {
		raw, err := os.ReadFile(r.Path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(workspace, "routines"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(workspace, "routines", r.Name+".md"), raw, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func copyDeclaredSkills(dir, workspace string, names []string) ([]contract.Skill, error) {
	var staged []contract.Skill
	for _, name := range names {
		if !skill.NamePattern.MatchString(name) {
			return nil, fmt.Errorf("declared skill %q is not a valid Agent Skills name", name)
		}
		found, err := skill.Find(dir, name)
		if err != nil {
			return nil, fmt.Errorf("declared skill unavailable: %w", err)
		}
		dest := filepath.Join(workspace, contract.SkillsDir, name)
		if err := filetree.CopyRegular(found.Dir, dest, filetree.Options{Mode: filetree.PreserveExecutables}); err != nil {
			return nil, err
		}
		staged = append(staged, contract.Skill{Name: name, Description: found.Description})
	}
	return staged, nil
}

//go:embed instruction.md
var instructionSrc string

var instructionTmpl = template.Must(template.New("instruction").Parse(instructionSrc))

type instructionData struct {
	AgentName     string
	Instructions  string
	RoutineName   string
	RunID         string
	RecordsEvents bool
	Reports       bool
	Changes       string
	Marker        string
	Variables     string
}

// buildSpec is where a routine's frontmatter becomes the model process's
// authority: the harness registers exactly the tools granted here, so a grant
// left out is a tool the model cannot call.
func buildSpec(agent *config.Agent, r *routine.Routine, model string, skills []contract.Skill, attempt Attempt) (contract.Spec, error) {
	system, err := RenderInstruction(agent, r, attempt.RunID)
	if err != nil {
		return contract.Spec{}, err
	}
	provider, _, _ := strings.Cut(model, "/")
	spec := contract.Spec{
		Model:    model,
		Effort:   EffectiveEffort(agent, r),
		BaseURL:  agent.ProviderBaseURL(provider),
		System:   system,
		Prompt:   r.Body,
		LogLevel: logging.Level.Level().String(),
		Grants: contract.Grants{
			ReadOnly:  attempt.ReadOnly,
			Webfetch:  r.Frontmatter.Webfetch,
			Websearch: r.Frontmatter.Websearch,
			Skills:    skills,
		},
	}
	for _, name := range r.Frontmatter.MCP {
		server, defined := agent.MCP[name]
		if !defined {
			return contract.Spec{}, fmt.Errorf("routine grants mcp server %q, which is not defined in %s", name, config.FileName)
		}
		spec.Grants.MCP = append(spec.Grants.MCP, contract.MCPServer{Name: name, URL: server.URL, Headers: server.RequestHeaders()})
	}
	return spec, nil
}

func RenderInstruction(agent *config.Agent, r *routine.Routine, runID string) (string, error) {
	var b strings.Builder
	err := instructionTmpl.Execute(&b, instructionData{
		AgentName:     agent.Name,
		Instructions:  strings.TrimSpace(agent.Instructions),
		RoutineName:   r.Name,
		RunID:         runID,
		RecordsEvents: r.Frontmatter.RecordsEvents(),
		Reports:       r.Frontmatter.Reports,
		Changes:       knowledge.ChangesFileName,
		Marker:        knowledge.ConsumeMarker,
		Variables:     variablesLine(agent),
	})
	return b.String(), err
}

func formatAttemptTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func variablesLine(agent *config.Agent) string {
	names := slices.Sorted(maps.Keys(agent.Variables))
	for i, n := range names {
		names[i] = "$" + strings.ToUpper(n)
	}
	return strings.Join(names, ", ")
}
