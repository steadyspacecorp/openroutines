package runner

import (
	"github.com/steadyspacecorp/openroutines/internal/config"
	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
	"github.com/steadyspacecorp/openroutines/internal/routine"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func specFor(t *testing.T, agent *config.Agent, attempt Attempt, fm routine.Frontmatter, skills ...contract.Skill) contract.Spec {
	t.Helper()
	if agent == nil {
		agent = &config.Agent{Name: "a", Instructions: "d"}
	}
	r := &routine.Routine{Name: "x", Frontmatter: fm, Body: "do the work"}
	spec, err := buildSpec(agent, r, "anthropic/claude", skills, attempt)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestSpecGrantsNothingByDefault(t *testing.T) {
	spec := specFor(t, nil, Attempt{RunID: "run_t"}, routine.Frontmatter{})
	if g := spec.Grants; g.ReadOnly || g.Webfetch || g.Websearch || len(g.Skills) != 0 || len(g.MCP) != 0 {
		t.Fatalf("a routine that declares nothing was granted something: %+v", g)
	}
	if spec.Model != "anthropic/claude" || spec.Prompt != "do the work" || !strings.Contains(spec.System, "You are a") {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestSpecCarriesFrontmatterGrants(t *testing.T) {
	fm := routine.Frontmatter{Webfetch: true, Websearch: true, Effort: "high"}
	spec := specFor(t, nil, Attempt{RunID: "run_t"}, fm, contract.Skill{Name: "s1", Description: "a skill"})
	if g := spec.Grants; !g.Webfetch || !g.Websearch || len(g.Skills) != 1 || g.Skills[0].Name != "s1" {
		t.Fatalf("grants = %+v", g)
	}
	if spec.Effort != "high" {
		t.Fatalf("effort = %q", spec.Effort)
	}
}

func TestSpecMarksAKnowledgeBriefingReadOnly(t *testing.T) {
	spec := specFor(t, nil, Attempt{ReadOnly: true}, routine.Frontmatter{})
	if !spec.Grants.ReadOnly {
		t.Fatal("a read-only attempt must stage a read-only spec")
	}
}

func TestSpecGrantsOnlyNamedMCPServersAndHoldsNoSecret(t *testing.T) {
	agent := &config.Agent{Name: "a", MCP: map[string]config.MCPServer{
		"steady": {URL: "https://example.com/mcp", Credential: "steady_token"},
		"other":  {URL: "https://example.org/mcp"},
	}}
	spec := specFor(t, agent, Attempt{RunID: "run_t"}, routine.Frontmatter{MCP: []string{"steady"}})
	if len(spec.Grants.MCP) != 1 || spec.Grants.MCP[0].Name != "steady" || spec.Grants.MCP[0].URL != "https://example.com/mcp" {
		t.Fatalf("mcp grants = %+v", spec.Grants.MCP)
	}
	if got := spec.Grants.MCP[0].Headers["Authorization"]; got != "Bearer {env:STEADY_TOKEN}" {
		t.Fatalf("the spec must name the credential, never hold it: %q", got)
	}

	r := &routine.Routine{Name: "x", Frontmatter: routine.Frontmatter{MCP: []string{"undefined"}}}
	if _, err := buildSpec(agent, r, "anthropic/claude", nil, Attempt{}); err == nil {
		t.Fatal("granting an undefined server must fail staging")
	}
}

func TestSpecCarriesAConfiguredProviderEndpoint(t *testing.T) {
	agent := &config.Agent{Name: "a", Providers: map[string]config.Provider{"gateway": {BaseURL: "https://gateway.example.com/v1"}}}
	r := &routine.Routine{Name: "x"}
	spec, err := buildSpec(agent, r, "gateway/some-model", nil, Attempt{})
	if err != nil {
		t.Fatal(err)
	}
	if spec.BaseURL != "https://gateway.example.com/v1" {
		t.Fatalf("base URL = %q", spec.BaseURL)
	}
}

func TestBuildWorkspaceAllowList(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"openroutines.yml":  "name: t\n",
		"opencode.json":     "{}",
		"routines/daily.md": "---\nschedule: \"0 9 * * *\"\n---\nwork",
		".openroutines/plugins/demo/routines/plugin-daily.md": "---\nschedule: \"0 10 * * *\"\n---\nplugin work",
		".openroutines/credentials.yml.enc":                   "ORV1:ciphertext",
		"master.key":                                          "hex",
		"deploy.key":                                          "PRIVATE KEY",
		"agent_deploy_key":                                    "PRIVATE KEY",
		"AGENTS.md":                                           "dev rules",
		"CLAUDE.md":                                           "dev rules",
		"README.md":                                           "docs",
		"Dockerfile":                                          "FROM x",
		".openroutines/version":                               "v0",
		"skills/s1/SKILL.md":                                  "skill",
		"knowledge/events.md":                                 "events",
		".git/config":                                         "git",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	workspace := t.TempDir()
	if err := buildWorkspace(dir, workspace, "daily"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"openroutines.yml", "routines/daily.md", "routines/plugin-daily.md"} {
		if _, err := os.Stat(filepath.Join(workspace, f)); err != nil {
			t.Errorf("%s should travel into the workspace: %v", f, err)
		}
	}
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"openroutines.yml": true, "routines": true}
	for _, e := range entries {
		if !allowed[e.Name()] {
			t.Errorf("%s leaked into the run workspace", e.Name())
		}
	}
}

func TestBuildWorkspaceIsolatesOtherRoutinesParseErrors(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"openroutines.yaml":                              "name: t\n",
		"routines/daily.md":                              "---\nschedule: \"0 9 * * *\"\n---\nwork",
		"routines/typo.md":                               "---\nschedule: \"0 9 * * *\"\nactve: false\n---\nbroken",
		"routines/twin.md":                               "---\nschedule: \"0 9 * * *\"\n---\nmine",
		".openroutines/plugins/demo/routines/twin.md":    "---\nschedule: \"0 9 * * *\"\n---\ntheirs",
		".openroutines/plugins/demo/routines/plugged.md": "---\nschedule: \"0 10 * * *\"\n---\nplugin work",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	workspace := t.TempDir()
	if err := buildWorkspace(dir, workspace, "daily"); err != nil {
		t.Fatalf("a sibling's parse error must not fail this routine's run: %v", err)
	}
	for _, f := range []string{"routines/daily.md", "routines/plugged.md", "routines/twin.md"} {
		if _, err := os.Stat(filepath.Join(workspace, f)); err != nil {
			t.Errorf("%s should travel into the workspace: %v", f, err)
		}
	}
	for _, f := range []string{"routines/typo.md"} {
		if _, err := os.Stat(filepath.Join(workspace, f)); err == nil {
			t.Errorf("%s does not load and must not travel into the workspace", f)
		}
	}

	if err := buildWorkspace(dir, t.TempDir(), "typo"); err == nil {
		t.Error("the broken routine's own run must fail")
	} else if !strings.Contains(err.Error(), "frontmatter") {
		t.Errorf("want the parse error, got %v", err)
	}
	if err := buildWorkspace(dir, t.TempDir(), "twin"); err != nil {
		t.Errorf("the agent-owned routine should override its plugin namesake: %v", err)
	}
}

func TestInstructionRendering(t *testing.T) {
	agent := &config.Agent{Name: "test-agent", Instructions: "Tests things"}
	render := func(fm routine.Frontmatter) string {
		t.Helper()
		r := &routine.Routine{Name: "sample", Frontmatter: fm}
		rendered, err := RenderInstruction(agent, r, "run_x")
		if err != nil {
			t.Fatal(err)
		}
		return rendered
	}

	agent.Variables = map[string]string{"product_repo": "acme/widgets", "docs_url": "https://docs.example.com"}
	full := render(routine.Frontmatter{Reports: true, Teamwork: routine.TeamworkFull})
	for _, want := range []string{
		"You are test-agent",
		"Your standing instructions: Tests things",
		"routine \"sample\" (run run_x)",
		"knowledge/ledgers/sample.md",
		"Every run appends at least one event",
		"Full facts with real links",
		"./changes.md",
		"knowledge/CONSUMED",
		"$DOCS_URL, $PRODUCT_REPO",
		"$TMPDIR",
	} {
		if !strings.Contains(full, want) {
			t.Fatalf("instruction missing %q:\n%s", want, full)
		}
	}
	if strings.Contains(full, "{{") {
		t.Fatalf("template syntax leaked into instruction:\n%s", full)
	}
	for _, want := range []string{"it happened -> append an event", "state, not a log"} {
		if !strings.Contains(full, want) {
			t.Fatalf("instruction missing %q:\n%s", want, full)
		}
	}
	if strings.Contains(full, "does not record events") {
		t.Fatalf("no-events rule rendered for an events-recording routine:\n%s", full)
	}
	plain := render(routine.Frontmatter{Teamwork: routine.TeamworkOff})
	for _, banned := range []string{"Every run appends", "This routine reports", "append an event to knowledge/new-events.md"} {
		if strings.Contains(plain, banned) {
			t.Fatalf("conditional block %q rendered when its flag was off:\n%s", banned, plain)
		}
	}
	for _, want := range []string{"does not record events", "there is no knowledge/new-events.md"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("teamwork: off instruction missing %q:\n%s", want, plain)
		}
	}
	reporter := render(routine.Frontmatter{Reports: true})
	if !strings.Contains(reporter, "This routine reports") {
		t.Fatalf("reports: true should render the reporting block:\n%s", reporter)
	}
	if strings.Contains(reporter, "Every run appends") {
		t.Fatalf("reports: true alone should imply teamwork: off, not record events:\n%s", reporter)
	}
	agent.Variables = nil
	if got := render(routine.Frontmatter{}); strings.Contains(got, "configuration variables") {
		t.Fatalf("variables block rendered with no variables configured:\n%s", got)
	}
	agent.Instructions = ""
	if got := render(routine.Frontmatter{}); strings.Contains(got, "standing instructions") || !strings.Contains(got, "You are test-agent, an autonomous agent.\n") {
		t.Fatalf("unset instructions must render a bare identity line:\n%s", got)
	}
}

func TestCopyDeclaredSkillsRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "victim")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("x"), 0o644)
	for _, bad := range []string{"../victim", "../../x", "/abs", "a/b", ".."} {
		if _, err := copyDeclaredSkills(filepath.Join(dir, "agent"), t.TempDir(), []string{bad}); err == nil {
			t.Errorf("skill name %q should be rejected", bad)
		}
	}
}

func TestCopyDeclaredSkillsPreservesExecutableFiles(t *testing.T) {
	agent := t.TempDir()
	skillDir := filepath.Join(agent, "skills", "demo")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]fs.FileMode{
		"SKILL.md": 0o644,
		"run.sh":   0o755,
	} {
		if err := os.WriteFile(filepath.Join(skillDir, path), []byte("---\nname: demo\ndescription: demo\n---\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	workspace := t.TempDir()
	staged, err := copyDeclaredSkills(agent, workspace, []string{"demo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != 1 || staged[0].Name != "demo" || staged[0].Description != "demo" {
		t.Fatalf("staged skills = %+v", staged)
	}
	for path, want := range map[string]fs.FileMode{
		"SKILL.md": 0o644,
		"run.sh":   0o755,
	} {
		info, err := os.Stat(filepath.Join(workspace, "skills", "demo", path))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
}

func TestSpecEffortFallsBackToTheAgentDefault(t *testing.T) {
	agent := &config.Agent{Name: "a", Defaults: config.Defaults{Effort: "high"}}
	if spec := specFor(t, agent, Attempt{}, routine.Frontmatter{}); spec.Effort != "high" {
		t.Errorf("effort = %q, want the agent default", spec.Effort)
	}
	if spec := specFor(t, agent, Attempt{}, routine.Frontmatter{Effort: "low"}); spec.Effort != "low" {
		t.Errorf("effort = %q, want the routine's own", spec.Effort)
	}
}
