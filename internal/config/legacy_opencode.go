package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Agents scaffolded before the native harness kept MCP servers and custom
// provider endpoints in opencode.json. Nothing reads that file at run time
// any more; update migrates what it held.
const LegacyOpenCodeFileName = "opencode.json"

func HasLegacyOpenCode(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, LegacyOpenCodeFileName))
	return err == nil
}

var bearerEnvReference = regexp.MustCompile(`^Bearer \{env:([A-Z0-9_]+)\}$`)

// MigrateLegacyOpenCode moves MCP servers and provider base URLs from
// opencode.json into the agent's configuration and removes the file. Entries
// already defined in openroutines.yml win. The notes say what moved and spell
// out every provider setting that was left behind, value included, because
// the file that held them is about to be deleted.
func MigrateLegacyOpenCode(dir string, agent *Agent) (notes []string, err error) {
	path := filepath.Join(dir, LegacyOpenCodeFileName)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var legacy struct {
		MCP map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcp"`
		Provider map[string]struct {
			Options struct {
				BaseURL string `json:"baseURL"`
			} `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return nil, fmt.Errorf("%s: %w", LegacyOpenCodeFileName, err)
	}

	for _, name := range slices.Sorted(maps.Keys(legacy.MCP)) {
		entry := legacy.MCP[name]
		switch {
		case entry.URL == "":
			notes = append(notes, fmt.Sprintf("mcp server %q was not migrated: only remote servers (a url) are supported", name))
			continue
		case agent.MCP[name].URL != "":
			notes = append(notes, fmt.Sprintf("mcp server %q is already defined in %s -- kept as it is", name, FileName))
			continue
		}
		server := MCPServer{URL: entry.URL, Headers: entry.Headers}
		if match := bearerEnvReference.FindStringSubmatch(entry.Headers["Authorization"]); match != nil {
			server.Credential = strings.ToLower(match[1])
			server.Headers = maps.Clone(entry.Headers)
			delete(server.Headers, "Authorization")
		}
		if len(server.Headers) == 0 {
			server.Headers = nil
		}
		if agent.MCP == nil {
			agent.MCP = map[string]MCPServer{}
		}
		agent.MCP[name] = server
		notes = append(notes, fmt.Sprintf("moved mcp server %q to %s", name, FileName))
	}
	for _, id := range slices.Sorted(maps.Keys(legacy.Provider)) {
		baseURL := legacy.Provider[id].Options.BaseURL
		if baseURL == "" || agent.Providers[id].BaseURL != "" {
			continue
		}
		if agent.Providers == nil {
			agent.Providers = map[string]Provider{}
		}
		agent.Providers[id] = Provider{BaseURL: baseURL}
		notes = append(notes, fmt.Sprintf("moved provider %q base URL to %s", id, FileName))
	}
	effort, unambiguous := legacyDefaultEffort(raw)
	movedEffort := unambiguous && agent.Defaults.Effort == ""
	if movedEffort {
		agent.Defaults.Effort = effort
		notes = append(notes, fmt.Sprintf("moved reasoning effort %q to defaults.effort in %s -- it now applies to every routine that does not set its own", effort, FileName))
	}
	notes = append(notes, droppedProviderSettings(raw, movedEffort)...)

	if err := agent.Save(dir); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		return nil, err
	}
	return append(notes, fmt.Sprintf("removed %s -- runs no longer read it", LegacyOpenCodeFileName)), nil
}

const legacyEffortSuffix = "reasoning.effort = "

// opencode tied reasoning effort to a model; here it is the agent's default.
// The two only mean the same thing when every model that set one agreed.
func legacyDefaultEffort(raw []byte) (string, bool) {
	var legacy struct {
		Provider map[string]map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return "", false
	}
	efforts := map[string]bool{}
	for _, provider := range legacy.Provider {
		for _, setting := range flattenSettings("", provider) {
			if _, value, found := strings.Cut(setting, legacyEffortSuffix); found {
				efforts[strings.Trim(value, `"`)] = true
			}
		}
	}
	if len(efforts) != 1 {
		return "", false
	}
	effort := slices.Collect(maps.Keys(efforts))[0]
	return effort, EffortPattern.MatchString(effort)
}

func droppedProviderSettings(raw []byte, movedEffort bool) []string {
	var legacy struct {
		Provider map[string]map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return nil
	}
	var notes []string
	effort := false
	for _, id := range slices.Sorted(maps.Keys(legacy.Provider)) {
		settings := flattenSettings("", legacy.Provider[id])
		// baseURL is what moved; npm picked opencode's client package and
		// means nothing here.
		settings = slices.DeleteFunc(settings, func(setting string) bool {
			return strings.HasPrefix(setting, "options.baseURL = ") || strings.HasPrefix(setting, "npm = ") ||
				movedEffort && strings.Contains(setting, legacyEffortSuffix)
		})
		if len(settings) == 0 {
			continue
		}
		notes = append(notes, fmt.Sprintf("provider %q had settings that were NOT carried over:", id))
		for _, setting := range settings {
			notes = append(notes, "  "+setting)
			effort = effort || strings.Contains(setting, legacyEffortSuffix)
		}
	}
	if len(notes) == 0 {
		return nil
	}
	notes = append(notes, "  routing, data-policy, and header settings have no place in "+FileName+" -- enforce them at the provider, on the API key this agent uses")
	if effort {
		notes = append(notes, "  reasoning effort was not moved because it was ambiguous: set defaults.effort in "+FileName+", or effort: in a routine's frontmatter")
	}
	return notes
}

func flattenSettings(prefix string, value map[string]any) []string {
	var settings []string
	for _, key := range slices.Sorted(maps.Keys(value)) {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := value[key].(map[string]any); ok && len(nested) > 0 {
			settings = append(settings, flattenSettings(path, nested)...)
			continue
		}
		encoded, err := json.Marshal(value[key])
		if err != nil {
			continue
		}
		settings = append(settings, path+" = "+string(encoded))
	}
	return settings
}
