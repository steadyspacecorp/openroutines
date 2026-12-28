package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const PiFileName = "pi.json"

type Pi struct {
	Providers map[string]map[string]any `json:"providers,omitempty"`
	Servers   map[string]map[string]any `json:"mcpServers,omitempty"`
	Missing   bool                      `json:"-"`
}

func LoadPi(dir string) (*Pi, error) {
	raw, err := os.ReadFile(filepath.Join(dir, PiFileName))
	if os.IsNotExist(err) {
		if _, err := os.Stat(filepath.Join(dir, legacyHarness)); err == nil {
			return &Pi{}, fmt.Errorf("run openroutines update to migrate the agent to %s", PiFileName)
		}
		return &Pi{Missing: true}, nil
	}
	if err != nil {
		return &Pi{}, err
	}
	var p Pi
	if err := decodePi(raw, &p); err != nil {
		return &Pi{}, fmt.Errorf("%s: %w", PiFileName, err)
	}
	return &p, nil
}

func decodePi(raw []byte, p *Pi) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields == nil {
		return fmt.Errorf("expected an object")
	}
	for k := range fields {
		if k != "providers" && k != "mcpServers" && k != "$schema" {
			return fmt.Errorf("unexpected field %q (model selection belongs in openroutines.yml or routine frontmatter)", k)
		}
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return err
	}
	for name, s := range p.Servers {
		url, _ := s["url"].(string)
		command, _ := s["command"].(string)
		if name == "" || (url == "") == (command == "") {
			return fmt.Errorf("MCP server %q requires either url or command", name)
		}
	}
	for id, v := range p.Providers {
		if v == nil {
			return fmt.Errorf("empty provider %q", id)
		}
		if _, ok := v["apiKey"]; ok {
			return fmt.Errorf("store the %s provider key with openroutines credentials set instead", id)
		}
	}
	return nil
}

func (p *Pi) ProviderBaseURL(id string) string {
	u, _ := p.Providers[id]["baseUrl"].(string)
	return u
}

func (p *Pi) MCPServers() []string { return slices.Sorted(maps.Keys(p.Servers)) }

func (p *Pi) Drift(prefixes []string) []string {
	var warnings []string
	for _, id := range slices.Sorted(maps.Keys(p.Providers)) {
		if !slices.Contains(prefixes, id) {
			warnings = append(warnings, fmt.Sprintf("provider %q in pi.json is not referenced by any model in openroutines.yml defaults or routine frontmatter", id))
		}
	}
	return warnings
}

func mcpEntry(url, credential string) map[string]any {
	entry := map[string]any{"url": url}
	if credential != "" {
		entry["headers"] = map[string]any{"Authorization": "Bearer ${" + strings.ToUpper(credential) + "}"}
	}
	return entry
}

func MCPSnippet(name, url, credential string) string {
	entry, _ := json.Marshal(mcpEntry(url, credential))
	return fmt.Sprintf("%q: %s", name, entry)
}

func AddMCPServer(dir, name, url, credential string) error {
	path := filepath.Join(dir, PiFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var p Pi
	if err := decodePi(raw, &p); err != nil {
		return fmt.Errorf("%s: %w", PiFileName, err)
	}
	if _, exists := p.Servers[name]; exists {
		return fmt.Errorf("mcp server %q is already defined in %s", name, PiFileName)
	}
	if p.Servers == nil {
		p.Servers = make(map[string]map[string]any)
	}
	p.Servers[name] = mcpEntry(url, credential)
	out, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}
