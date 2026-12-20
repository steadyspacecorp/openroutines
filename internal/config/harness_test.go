package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeAgent(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const minimalAgent = "name: test\ntimezone: UTC\ndefaults:\n  model: anthropic/claude\n"

func TestMCPServerRequestHeaders(t *testing.T) {
	bearer := MCPServer{URL: "https://mcp.example.com", Credential: "linear_api_key"}
	if got := bearer.RequestHeaders()["Authorization"]; got != "Bearer {env:LINEAR_API_KEY}" {
		t.Errorf("Authorization = %q", got)
	}
	custom := MCPServer{URL: "https://mcp.example.com", Headers: map[string]string{"X-Api-Key": "{env:TRACKER_KEY}"}}
	if got := custom.RequestHeaders(); len(got) != 1 || got["X-Api-Key"] != "{env:TRACKER_KEY}" {
		t.Errorf("headers = %v", got)
	}
	if got := (MCPServer{URL: "https://mcp.example.com"}).RequestHeaders(); len(got) != 0 {
		t.Errorf("an open server got headers: %v", got)
	}
}

func TestHarnessProblems(t *testing.T) {
	dir := writeAgent(t, minimalAgent+`mcp:
  linear: { url: https://mcp.linear.app/mcp, credential: linear_api_key }
  Bad Name: { url: https://x.example.com }
  local: { url: "" }
  both: { url: https://x.example.com, credential: k, headers: { Authorization: x } }
providers:
  local-llm: { base_url: http://host:8080/v1 }
  broken: { base_url: nowhere }
`)
	agent, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	problems := strings.Join(agent.Problems(), "\n")
	for _, want := range []string{`"Bad Name" must be lowercase`, `"local" needs an http(s) url`, `"both" sets both`, `provider "broken" needs`} {
		if !strings.Contains(problems, want) {
			t.Errorf("problems lack %q:\n%s", want, problems)
		}
	}
	if strings.Contains(problems, `"linear"`) || strings.Contains(problems, "local-llm") {
		t.Errorf("valid entries were reported:\n%s", problems)
	}
	if agent.ProviderBaseURL("local-llm") != "http://host:8080/v1" || agent.ProviderBaseURL("anthropic") != "" {
		t.Errorf("ProviderBaseURL misread the providers block")
	}
}

func TestAddMCPServerKeepsTheRestOfTheFile(t *testing.T) {
	dir := writeAgent(t, "# identity\n"+minimalAgent)
	if err := AddMCPServer(dir, "linear", "https://mcp.linear.app/mcp", "linear_api_key"); err != nil {
		t.Fatal(err)
	}
	if err := AddMCPServer(dir, "linear", "https://elsewhere.example.com", ""); err == nil {
		t.Errorf("a second definition of the same server was accepted")
	}
	agent, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := agent.MCP["linear"]; got.URL != "https://mcp.linear.app/mcp" || got.Credential != "linear_api_key" {
		t.Errorf("server = %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !strings.Contains(string(raw), "# identity") {
		t.Errorf("comments were lost:\n%s", raw)
	}
}

func TestMigrateLegacyOpenCode(t *testing.T) {
	dir := writeAgent(t, minimalAgent+"mcp:\n  kept: { url: https://kept.example.com }\n")
	legacy := `{
  "permission": {"skill": {"*": "deny"}},
  "mcp": {
    "linear": {"type": "remote", "url": "https://mcp.linear.app/mcp", "headers": {"Authorization": "Bearer {env:LINEAR_API_KEY}"}},
    "tracker": {"type": "remote", "url": "https://t.example.com", "headers": {"X-Api-Key": "{env:TRACKER_KEY}"}},
    "kept": {"type": "remote", "url": "https://other.example.com"},
    "local": {"type": "local", "command": ["npx", "server"]}
  },
  "provider": {"local-llm": {"options": {"baseURL": "http://host:8080/v1"}}}
}`
	if err := os.WriteFile(filepath.Join(dir, LegacyOpenCodeFileName), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	agent, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := MigrateLegacyOpenCode(dir, agent)
	if err != nil {
		t.Fatal(err)
	}

	migrated, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := migrated.MCPServerNames(); !slices.Equal(got, []string{"kept", "linear", "tracker"}) {
		t.Errorf("servers = %v", got)
	}
	if got := migrated.MCP["linear"]; got.Credential != "linear_api_key" || len(got.Headers) != 0 {
		t.Errorf("a bearer header should become a credential: %+v", got)
	}
	if got := migrated.MCP["tracker"]; got.Credential != "" || got.Headers["X-Api-Key"] != "{env:TRACKER_KEY}" {
		t.Errorf("other headers should carry over: %+v", got)
	}
	if migrated.MCP["kept"].URL != "https://kept.example.com" {
		t.Errorf("an existing definition was overwritten")
	}
	if migrated.ProviderBaseURL("local-llm") != "http://host:8080/v1" {
		t.Errorf("provider base URL was not migrated")
	}
	if HasLegacyOpenCode(dir) {
		t.Errorf("opencode.json was left behind")
	}
	joined := strings.Join(notes, "\n")
	for _, want := range []string{`"local" was not migrated`, `"kept" is already defined`, `moved mcp server "linear"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes lack %q:\n%s", want, joined)
		}
	}
	if problems := migrated.Problems(); len(problems) != 0 {
		t.Errorf("the migrated configuration has problems: %v", problems)
	}
}

func TestMigrateLegacyOpenCodeWithoutTheFile(t *testing.T) {
	dir := writeAgent(t, minimalAgent)
	agent, _ := Load(dir)
	if notes, err := MigrateLegacyOpenCode(dir, agent); err != nil || notes != nil {
		t.Errorf("notes = %v, err = %v", notes, err)
	}
}

func TestMigrateLegacyOpenCodeReportsProviderSettingsItDrops(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
		"provider": {
			"gateway": {"options": {"baseURL": "https://gateway.example.com/v1"}},
			"openrouter": {
				"options": {"headers": {"X-Title": "OpenRoutines"}},
				"models": {
					"vendor/model": {"options": {
						"reasoning": {"effort": "high"},
						"provider": {"only": ["alpha", "beta"], "data_collection": "deny"}
					}}
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, LegacyOpenCodeFileName), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	agent := &Agent{Name: "t", Timezone: "UTC", Defaults: Defaults{Model: "openrouter/vendor/model"}}
	notes, err := MigrateLegacyOpenCode(dir, agent)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(notes, "\n")
	for _, want := range []string{
		`provider "openrouter" had settings that were NOT carried over:`,
		`  models.vendor/model.options.provider.data_collection = "deny"`,
		`  models.vendor/model.options.provider.only = ["alpha","beta"]`,
		`moved reasoning effort "high" to defaults.effort`,
		`  options.headers.X-Title = "OpenRoutines"`,
		"on the API key this agent uses",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("notes lack %q:\n%s", want, got)
		}
	}
	if agent.Defaults.Effort != "high" || strings.Contains(got, "reasoning.effort =") {
		t.Errorf("effort = %q; a moved effort must not also be reported as dropped:\n%s", agent.Defaults.Effort, got)
	}
	if strings.Contains(got, `provider "gateway" had settings`) || strings.Contains(got, "baseURL") {
		t.Errorf("a provider whose only setting moved was reported as dropped:\n%s", got)
	}
}

func TestMigrateLegacyOpenCodeLeavesAmbiguousEffortToThePerson(t *testing.T) {
	for name, tc := range map[string]struct {
		legacy  string
		current string
	}{
		"models disagree": {
			legacy: `{"provider":{"openrouter":{"models":{
				"a":{"options":{"reasoning":{"effort":"high"}}},
				"b":{"options":{"reasoning":{"effort":"low"}}}}}}}`,
		},
		"a default is already set": {
			legacy:  `{"provider":{"openrouter":{"models":{"a":{"options":{"reasoning":{"effort":"high"}}}}}}}`,
			current: "medium",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, LegacyOpenCodeFileName), []byte(tc.legacy), 0o644); err != nil {
				t.Fatal(err)
			}
			agent := &Agent{Name: "t", Timezone: "UTC", Defaults: Defaults{Model: "openrouter/a", Effort: tc.current}}
			notes, err := MigrateLegacyOpenCode(dir, agent)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(notes, "\n")
			if agent.Defaults.Effort != tc.current {
				t.Errorf("defaults.effort = %q, want it left at %q", agent.Defaults.Effort, tc.current)
			}
			for _, want := range []string{`models.a.options.reasoning.effort = "high"`, "reasoning effort was not moved"} {
				if !strings.Contains(got, want) {
					t.Errorf("notes lack %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestDefaultsEffortIsValidated(t *testing.T) {
	agent := &Agent{Name: "t", Timezone: "UTC", Defaults: Defaults{Model: "a/b", Effort: "Very High"}}
	if problems := strings.Join(agent.Problems(), "\n"); !strings.Contains(problems, "defaults.effort") {
		t.Errorf("an invalid default effort was accepted: %s", problems)
	}
}
