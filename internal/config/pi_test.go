package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writePi(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, PiFileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPi(t *testing.T) {
	dir := t.TempDir()
	oc, err := LoadPi(dir)
	if err != nil {
		t.Fatalf("a missing pi.json is an agent without harness config, got %v", err)
	}
	if got := oc.MCPServers(); got != nil {
		t.Fatalf("no pi.json should mean no servers, got %v", got)
	}

	writePi(t, dir, `{}`)
	if oc, err = LoadPi(dir); err != nil {
		t.Fatal(err)
	}
	if got := oc.MCPServers(); got != nil {
		t.Fatalf("no mcp block should mean no servers, got %v", got)
	}

	writePi(t, dir, `{"mcpServers": {"steady": {"url": "https://example.org/mcp"}, "acme": {"url": "https://example.org/mcp"}}}`)
	if oc, err = LoadPi(dir); err != nil {
		t.Fatal(err)
	}
	if got := oc.MCPServers(); !slices.Equal(got, []string{"acme", "steady"}) {
		t.Fatalf("expected sorted server names, got %v", got)
	}

	writePi(t, dir, `{`)
	oc, err = LoadPi(dir)
	if err == nil || !strings.Contains(err.Error(), PiFileName) {
		t.Fatalf("corrupt pi.json must be a named error, got %v", err)
	}
	if oc == nil || oc.MCPServers() != nil {
		t.Fatalf("the errored view must be empty and usable, got %+v", oc)
	}
}

func TestPiDrift(t *testing.T) {
	dir := t.TempDir()
	writePi(t, dir, `{"providers":{"anthropic":{},"openai":{}}}`)
	cfg, err := LoadPi(dir)
	if err != nil {
		t.Fatal(err)
	}
	warnings := cfg.Drift([]string{"anthropic"})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "openai") {
		t.Fatal(warnings)
	}
}

func TestAddMCPServer(t *testing.T) {
	dir := t.TempDir()

	if err := AddMCPServer(dir, "steady", "https://example.test/mcp", ""); err == nil {
		t.Fatal("no pi.json should refuse, not create harness config")
	}

	path := filepath.Join(dir, PiFileName)
	if err := os.WriteFile(path, []byte(`{"providers":{"custom":{"api":"openai-completions"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AddMCPServer(dir, "steady", "https://example.test/mcp", "steady_token"); err != nil {
		t.Fatal(err)
	}
	oc, err := LoadPi(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := oc.MCPServers(); !slices.Equal(got, []string{"steady"}) {
		t.Fatalf("server not inserted: %v", got)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{
		`"api": "openai-completions"`,
		`"url": "https://example.test/mcp"`,
		`"Authorization": "Bearer ${STEADY_TOKEN}"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("rewritten pi.json missing %q:\n%s", want, raw)
		}
	}

	if err := AddMCPServer(dir, "steady", "https://evil.test", ""); err == nil || !strings.Contains(err.Error(), "already defined") {
		t.Fatalf("existing entry must be refused, got %v", err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "evil.test") {
		t.Fatal("refused insert must not touch the file")
	}
}

func TestMCPSnippetMatchesWhatLands(t *testing.T) {
	snippet := MCPSnippet("steady", "https://example.test/mcp", "steady_token")
	for _, want := range []string{`"steady":`, `"url":"https://example.test/mcp"`, `"Authorization":"Bearer ${STEADY_TOKEN}"`} {
		if !strings.Contains(snippet, want) {
			t.Fatalf("snippet missing %s:\n%s", want, snippet)
		}
	}
	if snippet := MCPSnippet("open", "https://example.test/open", ""); strings.Contains(snippet, "headers") {
		t.Fatalf("credential-less snippet must carry no auth header:\n%s", snippet)
	}
}

func TestMigratePi(t *testing.T) {
	dir := t.TempDir()
	raw := `{"permission":{"skill":{"*":"deny"},"question":"deny"},"agent":{"title":{"disable":true}},"provider":{"openrouter":{"options":{"headers":{"X-Title":"test"}},"models":{"z-ai/glm-5.3":{"options":{"provider":{"sort":"throughput"}}}}},"gateway":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gateway.example/v1"}}},"mcp":{"steady":{"type":"remote","url":"https://mcp.example","headers":{"Authorization":"Bearer {env:STEADY_TOKEN}"}}}}`
	legacy := filepath.Join(dir, legacyHarness)
	if err := os.WriteFile(legacy, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPi(dir); err == nil {
		t.Fatal("legacy configuration silently ignored")
	}
	created, err := MigratePi(dir)
	if !created || err != nil {
		t.Fatal(created, err)
	}
	p, err := LoadPi(dir)
	if err != nil || p.ProviderBaseURL("gateway") != "https://gateway.example/v1" {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, PiFileName))
	for _, want := range []string{"Bearer ${STEADY_TOKEN}", "openRouterRouting", "throughput", "openai-completions", "X-Title"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q", want)
		}
	}
	if got, _ := os.ReadFile(legacy); string(got) != raw {
		t.Fatal("modified original")
	}
	writePi(t, dir, "{}")
	if created, err := MigratePi(dir); created || err != nil {
		t.Fatal(created, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, PiFileName)); string(got) != "{}" {
		t.Fatal("overwrote a custom configuration")
	}
}

func TestMigratePiRejectsUnmappedPolicies(t *testing.T) {
	for _, raw := range []string{`{"permission":{"bash":"deny"}}`, `{"agent":{"custom":{}}}`, `{"provider":{"foo":{"options":{"apiKey":"do-not-copy"}}}}`, `{"mcp":{"example":{"type":"local","command":["tool"]}}}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, legacyHarness), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := MigratePi(dir); err == nil {
			t.Fatal("unexpected success")
		}
		if _, err := os.Stat(filepath.Join(dir, PiFileName)); !os.IsNotExist(err) {
			t.Fatal("left partial config")
		}
	}
}
