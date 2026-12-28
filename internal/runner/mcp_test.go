package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steadyspacecorp/openroutines/internal/config"
	"github.com/steadyspacecorp/openroutines/internal/routine"
)

func TestPiScope(t *testing.T) {
	cfg := &config.Pi{Providers: map[string]map[string]any{"gateway": {"api": "openai-completions", "baseUrl": "https://example.com"}, "other": {"baseUrl": "not-granted"}}, Servers: map[string]map[string]any{"steady": {"url": "https://example.com"}, "slack": {"url": "not-granted"}}}
	for _, tc := range []struct {
		name            string
		readOnly        bool
		fm              routine.Frontmatter
		tools           string
		allowed, denied []string
	}{
		{"summary", true, routine.Frontmatter{MCP: []string{"steady"}, Webfetch: true, Websearch: true, Skills: []string{"foo"}}, "read,grep,find,ls", []string{"--no-mcp"}, []string{"builtin:mcp", "./skills", "webfetch", "bash", "edit", "write"}},
		{"no grants", false, routine.Frontmatter{}, "read,grep,find,ls,bash,edit,write", []string{"--no-mcp"}, []string{"builtin:mcp", "./skills", "webfetch"}},
		{"scoped", false, routine.Frontmatter{MCP: []string{"steady"}, Webfetch: true, Websearch: true, Skills: []string{"foo"}, Effort: "low"}, "read,grep,find,ls,bash,edit,write,webfetch,mcp__*", []string{"--skill ./skills/foo/SKILL.md", "--extension builtin:mcp", "--extension ./webfetch.js", "--thinking low"}, []string{"--no-mcp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			args, err := preparePi(ws, cfg, &routine.Routine{Frontmatter: tc.fm}, "gateway/org/model", tc.readOnly)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(args, " ")
			for _, wanted := range append(tc.allowed, "--tools "+tc.tools, "--provider gateway --model org/model", "--no-extensions", "--no-skills", "--no-approve", "--no-context-files") {
				if !strings.Contains(got, wanted) {
					t.Fatalf("%s missing in %s", wanted, got)
				}
			}
			for _, bad := range tc.denied {
				if strings.Contains(got, bad) {
					t.Fatalf("%s present in %s", bad, got)
				}
			}
			home := filepath.Join(ws, attemptHomeName, ".pi", "agent")
			raw, err := os.ReadFile(filepath.Join(home, "mcp.json"))
			if tc.name == "scoped" {
				if err != nil || strings.Contains(string(raw), "not-granted") || !strings.Contains(string(raw), "steady") || !strings.Contains(string(raw), "web_search_exa") {
					t.Fatalf("invalid MCP configuration %s", raw)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("ungranted MCP servers")
			}
			raw, err = os.ReadFile(filepath.Join(home, "models.json"))
			if err != nil || strings.Contains(string(raw), "not-granted") || !strings.Contains(string(raw), "${GATEWAY_API_KEY}") || !strings.Contains(string(raw), "org/model") {
				t.Fatal(string(raw))
			}
		})
	}
}
func TestPiOpenRouterEffort(t *testing.T) {
	cfg := map[string]any{"modelOverrides": map[string]any{"org/model": map[string]any{"compat": map[string]any{"openRouterRouting": map[string]any{"sort": "throughput"}}}}}
	for _, level := range []string{"medium", "low", "high"} {
		raw, err := json.Marshal(piProvider(cfg, "openrouter", "org/model", level))
		if err != nil || !strings.Contains(string(raw), `"thinkingLevelMap":{"`+level+`":"`+level+`"}`) || !strings.Contains(string(raw), "throughput") {
			t.Fatalf("bad provider settings %s", raw)
		}
	}
}
